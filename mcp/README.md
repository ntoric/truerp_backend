# Built-in MCP server

The backend serves TruERP's [Model Context Protocol](https://modelcontextprotocol.io) server on its own origin.
Agent platforms (Goosebot) and AI connectors (ChatGPT, Claude, Gemini, Cursor) call the REST API through it as tools.

| Route | What |
|---|---|
| `POST/GET/DELETE /mcp` | Streamable HTTP. Use this one. |
| `GET /sse` + `POST /messages` | Legacy HTTP+SSE |
| `GET /.well-known/oauth-protected-resource[/mcp]` | RFC 9728 metadata, pointing at the backend's OAuth server |
| `GET /openapi.json` | ChatGPT Custom GPT Actions schema |

Every request needs `Authorization: Bearer <token>` from this backend: an OAuth token or a normal login token.
A connection narrows its tools with `?toolsets=essentials`, `?readonly=true`, `?include=…` or `?exclude=…`.
Super admins pick a store with `X-Store-ID` or `?store_id=`. Settings are the `MCP_*` variables in `../.env.example`.

## How a tool call runs

Tools never touch the database directly. Each call is dispatched **in-process through the gin router** (`client.go`)
with the caller's token and the caller's IP, so `AuthRequired`, OAuth scope checks, store scoping, role permissions,
rate limits and the audit log apply exactly as they do to the REST API. A `read` token can't change data through MCP
because the backend refuses it, not because the MCP layer filters it.

Agent scopes:
- `customer`: `customer.go` swaps the token plus the chat's verified identity for a 15-minute portal token.
- `staff_chat`: `staff_chat.go` and `server.go` act as the staff member who linked the chat.

## The catalog

`catalog/<toolset>.json` holds the tools in the order they are listed. `catalog/meta.json` holds the toolset order and
descriptions, the presets (`essentials`), the opt-in toolsets, and the server instructions. Each tool has:

```json
{
  "name": "list_invoices",
  "description": "List sales invoices with status/party/search/date filters and sorting.",
  "spec": { "kind": "endpoint", "method": "GET", "path": "/api/v1/invoices", "param_style": "auto", "paginated": true },
  "annotations": { "readOnlyHint": true, "destructiveHint": false, "idempotentHint": true, "openWorldHint": false },
  "inputSchema": { "type": "object", "properties": { "…": {} }, "additionalProperties": false }
}
```

| `spec.kind` | Behaviour |
|---|---|
| `endpoint` | One REST call. `:params` in `path` come from the arguments (`:product-id` ← `product_id`). Other arguments go to the query string for GET/DELETE and to the JSON body otherwise (`param_style` `query`/`body` overrides). `paginated` list tools get `page=1&per_page=MCP_DEFAULT_PAGE_SIZE` when the model gives neither. |
| `download` | Binary response (PDF, Excel, ZIP). `method` POST sends the arguments as a JSON body. Gets a `delivery` argument automatically (see below). |
| `upload` | Multipart upload. The model passes `csv_data` or `file_base64` (+ `file_name`), and the other arguments become form fields. |
| `merge` | Safe partial settings update: GET `get_path`, overlay the given fields, then send to `put_path`. `secret_keys` are never copied from the masked GET. |
| `custom`, `native` | Implemented in Go: `native.go` (search/fetch and a few downloads), `list_pdf.go` (`export_list_pdf`), `customer.go`, `staff_chat.go`. |

### File delivery

Every file tool (kind `download`, plus the native tools in `fileTools` in `files.go`) takes `delivery`:

- `embed` (default): the file comes back inline as a base64 `resource` block.
- `url`: the file is held in memory and the result has a temporary link, `{base}/mcp/files/{token}/{name}`, plus a JSON block with `download_url`, `file_name`, `mime_type`, `size_kb` and `expires_at`.
- `both`: the inline file and the link.

The link needs no login. Its 256-bit random token is the credential, so treat a link like the file itself. Settings: `MCP_FILE_URL_TTL_MINUTES` (default 30) and `MCP_FILE_STORE_MB` (default 200; the oldest files are evicted first). `{base}` is `MCP_PUBLIC_URL`, or the request's `X-Forwarded-Proto`/`Host`. Files live in one process's memory, so with several replicas `/mcp/files` must reach the same replica as the session (sticky routing, like `/mcp`).

### List PDFs

`export_list_pdf` turns any supported list (products, categories, parties, invoices, quotations, bills, orders, returns, payments, credit/debit notes, expenses, bank accounts, cash transactions, staff, warehouses) into a table PDF. It pages through the same REST list endpoint as the matching `list_*` tool, with the caller's token, so permissions and store scoping are unchanged. The PDF shows the business name, the active filters and a totals row. To add an entity, add an entry to `listEntities` in `list_pdf.go` and to the tool's `entity` enum in `catalog/reports.json`.

Input schemas use a small JSON Schema subset, validated by `schema.go` the way zod did before. Unknown keys of closed
objects are dropped, defaults are applied, and an optional `null` counts as omitted. Keep schemas free of `$ref`,
because Gemini rejects it.

### Adding or changing a tool

1. Add the entry to the right `catalog/<toolset>.json`, and to `meta.json` → `presets.essentials` if it belongs there.
   Set `readOnlyHint: true` only for tools that can't change data: `?readonly=true` relies on it.
2. A `native` tool also needs a function in `nativeTools` (see `native.go`).
3. Run `go test ./mcp/`. `TestCatalogRoutesExist` fails if a tool calls a route the backend doesn't register, and
   `TestCatalogSelection` fails if a `native`/`custom` tool has no Go implementation.

Clients see the change after they reconnect (or sync, in Goosebot).
