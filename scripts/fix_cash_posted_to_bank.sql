-- Repair: cash sale payments that were posted to a bank account because an
-- invoice edit changed a UPI/bank payment line to Cash and the form kept the
-- old bank account (fixed in SaleForm.tsx updateSplit).
--
-- Usage (dry run is the default and changes nothing):
--   docker exec -i truerp-postgres psql -U truerp -d truerp -v ON_ERROR_STOP=1 < fix_cash_posted_to_bank.sql
-- To apply, pass apply=1:
--   docker exec -i truerp-postgres psql -U truerp -d truerp -v ON_ERROR_STOP=1 -v apply=1 < fix_cash_posted_to_bank.sql
--
-- Touches only cash payments whose invoice had an earlier (now deleted)
-- non-cash payment on the same bank account, i.e. the edit pattern. Cash that
-- someone deliberately received into a bank is left alone.

\if :{?apply}
\else
  \set apply 0
\endif

begin;

create temp table fix on commit drop as
select p.id payment_id, p.user_id, p.invoice_id, i.invoice_number, p.amount_received amount,
       p.date::date pay_date, p.bank_account_id bank_id, ct.id ct_id
from payments p
join invoices i on i.id = p.invoice_id
join cash_transactions ct
  on ct.user_id = p.user_id and ct.reference = i.invoice_number and ct.deleted_at is null
 and ct.transaction_type = 'add' and ct.account_id = p.bank_account_id
 and abs(ct.amount - p.amount_received) < 0.01
 and abs(extract(epoch from ct.created_at - p.created_at)) < 5
where p.deleted_at is null and coalesce(p.status, '') != 'cancelled'
  and lower(trim(coalesce(p.mode, ''))) in ('', 'cash')
  and p.bank_account_id is not null
  and exists (
    select 1 from payments old
    where old.invoice_id = p.invoice_id and old.deleted_at is not null
      and lower(trim(coalesce(old.mode, ''))) in ('upi', 'card', 'bank_transfer', 'cheque', 'check')
      and old.bank_account_id = p.bank_account_id
      and old.created_at < p.created_at
  );

-- A payment must match exactly one cash/bank row, or we stop.
do $$
begin
  if exists (select 1 from fix group by payment_id having count(*) > 1)
     or exists (select 1 from fix group by ct_id having count(*) > 1) then
    raise exception 'ambiguous payment <-> cash_transaction match; review manually';
  end if;
end $$;

\echo '=== Payments to move to Cash in hand ==='
select coalesce(s.name, u.name) store, f.pay_date, f.invoice_number, f.amount, b.account_name from_account
from fix f left join stores s on s.owner_user_id = f.user_id left join users u on u.id = f.user_id
left join bank_accounts b on b.id = f.bank_id
order by 1, 2, 3;

\echo '=== Totals per store / account ==='
select coalesce(s.name, u.name) store, b.account_name, count(*) payments, sum(f.amount) total,
       b.balance balance_now, b.balance - sum(f.amount) balance_after
from fix f left join stores s on s.owner_user_id = f.user_id left join users u on u.id = f.user_id
join bank_accounts b on b.id = f.bank_id
group by 1, 2, b.balance order by 1;

-- 1. Bank balance: take the misrouted cash back out of the bank account.
update bank_accounts b set balance = b.balance - s.amt, updated_at = now()
from (select bank_id, sum(amount) amt from fix group by bank_id) s where b.id = s.bank_id;

-- 2. Cash & Bank row -> Cash in hand.
update cash_transactions set account_id = null, updated_at = now() where id in (select ct_id from fix);

-- 3. Payment record -> Cash in hand.
update payments set bank_account_id = null, updated_at = now() where id in (select payment_id from fix);

-- 4. Invoice header: drop the stale bank where the invoice's primary mode is cash.
update invoices set bank_account_id = null, updated_at = now()
where id in (select invoice_id from fix) and lower(trim(coalesce(payment_mode, ''))) = 'cash';

-- 5. GL: move each payment's debit line from Bank (1200) to Cash in Hand (1100), per store.
update ledgers l set account_id = cash_acc.id
from fix f
join accounts bank_acc on bank_acc.user_id = f.user_id and bank_acc.code = '1200'
join accounts cash_acc on cash_acc.user_id = f.user_id and cash_acc.code = '1100'
where l.reference_id = f.ct_id and l.transaction_type = 'payment_in' and l.account_id = bank_acc.id;

update accounts a set balance = a.balance - s.amt, updated_at = now()
from (select user_id, sum(amount) amt from fix group by user_id) s
where a.user_id = s.user_id and a.code = '1200';

update accounts a set balance = a.balance + s.amt, updated_at = now()
from (select user_id, sum(amount) amt from fix group by user_id) s
where a.user_id = s.user_id and a.code = '1100';

\if :apply
  commit;
  \echo '=== APPLIED ==='
\else
  rollback;
  \echo '=== DRY RUN: nothing changed. Re-run with -v apply=1 to apply. ==='
\endif
