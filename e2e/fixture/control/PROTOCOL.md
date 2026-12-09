# Test-control protocol, version 1

A server's test-control port lets the e2e harness set up accounts, read durable character state and clean up
persistent spawns without access to the server's databases. The client is package `e2e/fixture/control`; an
in-memory reference server for tests is `e2e/fixture/control/stub`. The operations and their semantics are the ten
of package `e2e/fixture` (`Accounts`, `State`, `Spawns`); this document fixes how they travel.

## 1. Transport

- TCP. Each message is one JSON object (UTF-8) on one line, ended by `\n`. No line may exceed 16 MiB.
- The client opens the connection and sends `hello` first. After a successful `hello`, the client sends requests
  and the server sends exactly one response per request.
- Every request carries an `id` (unsigned 64-bit, > 0, unique on the connection). The response echoes it. The
  client may send several requests before reading responses; the server may answer them in any order.
- A request without an `id`, or a line that is not valid JSON, is answered with `bad_request` (`id` 0 or absent)
  and the server closes the connection.
- Either side may close the connection at any time. The client fails the requests in flight with `unavailable` and
  opens a new connection (with a new `hello`) for the next operation.

## 2. Hello and versioning

Client, first line:

```json
{"op":"hello","version":1,"token":"<E2E_CONTROL_TOKEN>"}
```

Server, on success:

```json
{"ok":true,"result":{"version":1,"server":"<free text, e.g. build id>"}}
```

On failure the server replies with one of these and closes the connection:

```json
{"error":{"code":"unauthorized","msg":"bad token"}}
{"error":{"code":"unsupported_version","msg":"version 2 not supported","versions":[1]}}
{"error":{"code":"bad_request","msg":"first line must be hello"}}
```

- The server accepts only the versions it lists; it never downgrades silently.
- The client refuses a success reply whose `result.version` is not the version it sent.
- Within a version, both sides ignore unknown fields, so fields may be added. Removing or re-typing a field, or
  changing an operation's meaning, needs a new version.
- An operation the server does not implement is answered with `unsupported`.

## 3. Responses and errors

Success: `{"id":N,"ok":true,"result":{...}}`. Operations without a result return `"result":{}`.

Failure: `{"id":N,"error":{"code":"<code>","msg":"<text>"}}`. `msg` is for people; clients match on `code` only.

| Code | `fixture` sentinel | Meaning |
|---|---|---|
| `not_configured` | `ErrNotConfigured` | the server has no backend for this store |
| `unsupported` | `ErrUnsupported` | this server cannot answer this operation (oracle-only); also unknown ops |
| `not_found` | `ErrNotFound` | no such account or character |
| `exists` | `ErrExists` | `create_account`: the name is taken |
| `mismatch` | `ErrMismatch` | `delete_account`: the id's name is not `name` |
| `online` | `ErrOnline` | the account or character is online |
| `has_characters` | `ErrHasCharacters` | `purge_account`: characters remain |
| `unavailable` | `ErrUnavailable` | the server failed (storage error, shutting down) |
| `bad_request` | `ErrUnavailable` | malformed request |
| `unauthorized` | `ErrUnavailable` | `hello` with a wrong token |
| `unsupported_version` | `ErrUnavailable` | `hello` with a version the server does not speak |

The first eight codes map one to one to the sentinels. The client maps the protocol codes, any code it does not
know, transport errors, timeouts and malformed replies to `ErrUnavailable`; never to success.

## 4. Encoding rules

- **GUIDs** (player `ObjectGuid`, 64 bits) are JSON strings: `"0x"` and lowercase or uppercase hex digits, e.g.
  `"0x1f"`. Servers may also accept a decimal string. JSON numbers are not GUIDs: they lose precision above 2^53.
  Servers use the low 32 bits for characters.
- **Other ids and counts** (account ids, spawn ids, entries, map ids, item GUID lows) are JSON numbers (uint32).
- **Absent numeric fields are 0**; absent booleans are false; absent lists and maps are empty. A client may omit
  zero values (it does).
- **Maps keyed by an id** (`quests`, `cooldowns`) are JSON objects whose keys are the id in decimal.
- **Sets of ids** (`spells`, `achievements`) are JSON arrays in ascending order.
- **Times** are Unix seconds (int64). **Durations** are whole seconds (int64); the client truncates.
- **Positions** are JSON numbers (float32 range).
- **Names** are compared case-insensitively; servers store account names upper-cased.

## 5. Operations

Request fields are listed after `id` and `op`. Every operation must answer from the owner of the data, so that it
sees what a login starting now would see: the character's owning cell or map when the character is online, the
persistence layer when it is offline, the map's spawn store for spawns. **Reads are answered only after that
character's pending writes are durable**: a value changed in the world and not yet saved (`.save`, logout) must
not be visible. Otherwise "survives save" and "survives relog" tests pass without testing anything.

### 5.1 Accounts

| op | Request | Result | Errors |
|---|---|---|---|
| `ensure_account` | `"name"`, `"password"` | `{"account_id":N}` | |
| `create_account` | `"name"`, `"password"` | `{"account_id":N}` | `exists` |
| `set_gm_level` | `"name"`, `"level"` (0-255; 0 removes all access) | `{}` | `not_found` |
| `delete_account` | `"account_id"`, `"name"` | `{}` | `not_found`, `mismatch`, `online` |

- `ensure_account` creates the account (expansion 2) if it is missing, otherwise resets its password.
- `create_account` never touches an existing account.
- `set_gm_level` applies to all realms.
- `delete_account` checks that `account_id` is `name` first. It removes the account and its auth-side data (access,
  bans, mutes, realm character counts). If it fails after it started deleting, the account must be left unable to
  log in.

```json
{"id":1,"op":"create_account","name":"SPIKE00ab12cd","password":"test"}
{"id":1,"ok":true,"result":{"account_id":4711}}
{"id":2,"op":"delete_account","account_id":4711,"name":"SPIKE00ab12cd"}
{"id":2,"error":{"code":"online","msg":"account SPIKE00AB12CD"}}
```

### 5.2 State

| op | Request | Result | Errors |
|---|---|---|---|
| `load_character` | `"guid"`, `"facets"` | Character (below) | `not_found` |
| `shift_logout_time` | `"guid"`, `"seconds"` (may be negative) | `{}` | `not_found`, `online` |
| `clear_guild_state` | `"guid"` | `{}` | |
| `purge_account` | `"account_id"` | `{}` | `online`, `has_characters` |

`facets` is an array of names: `online`, `money`, `inventory`, `mail`, `quests`, `spells`, `cooldowns`,
`achievements`, `auras`, `instance_binds`, `guild`. An unknown name is `bad_request`. An empty array returns only
`guid` and `account`.

Character result. `guid` and `account` are always present; a facet that was not requested is omitted, and a
requested facet may be omitted when it is empty:

```json
{
  "guid": "0x42",
  "account": 4711,
  "online": true,
  "money": 1250,
  "inventory": [{"guid": 9001, "entry": 6948, "count": 1, "container": 0, "slot": 23}],
  "mail": [{"guid": 9100, "entry": 25, "count": 1}],
  "quests": {"12448": {"status": 3, "in_log": true}, "783": {"rewarded": true}},
  "spells": [133, 168],
  "cooldowns": {"32182": 1765300000},
  "achievements": [6],
  "auras": [23768],
  "instance_binds": [{"map": 649, "instance_id": 12, "difficulty": 1}],
  "guild_id": 3
}
```

| Facet | Content: what the next login would restore |
|---|---|
| `online` | whether the character is in the world |
| `money` | copper |
| `inventory` | every item in the character's own slots, bags, bank and keyring; `container` 0 = the character's own slots, else the GUID low of the bag item; mail not included |
| `mail` | items attached to mail the character received |
| `quests` | quests in the log (`in_log`, `status` with AzerothCore's `QuestStatus` meanings: 0 none, 1 complete, 3 incomplete, 5 failed) and the rewarded set (`rewarded`) |
| `spells` | known spells |
| `cooldowns` | cooldowns that would be restored: spell to end time, whole seconds; ended ones omitted |
| `achievements` | completed achievements |
| `auras` | spell ids of auras that would be restored |
| `instance_binds` | instance saves the character is bound to |
| `guild` | guild id, 0 = none |

- `shift_logout_time` adds `seconds` to the stored logout time; the next login computes offline effects (conjured
  item expiry, rest) from the new value.
- `clear_guild_state` leaves the character in no guild, leading no guild (a guild it led is disbanded with its
  bank), owning no petition and having signed none. It applies to live state too. No-op when there is nothing to
  clear.
- `purge_account` removes the account-scoped character-side data (tutorial flags, account data) once no character
  of the account is online and none remains. The caller deletes characters through the game protocol.

```json
{"id":7,"op":"load_character","guid":"0x42","facets":["money","inventory"]}
{"id":7,"ok":true,"result":{"guid":"0x42","account":4711,"money":1250,"inventory":[{"guid":9001,"entry":6948,"count":1,"slot":23}]}}
{"id":8,"op":"shift_logout_time","guid":"0x42","seconds":-3600}
{"id":8,"ok":true,"result":{}}
```

### 5.3 Spawns

| op | Request | Result | Errors |
|---|---|---|---|
| `query_spawns` | `"kind"`, `"map"`, `"entry"`, `"min_x"`, `"max_x"`, `"min_y"`, `"max_y"`, `"spawn_mask"`, `"phase_mask"` | `{"spawns":[Spawn...]}` | |
| `delete_spawn` | `"kind"`, `"spawn_id"` | `{}` | |

- `kind` is `"creature"` or `"gameobject"`; another value is `unsupported`.
- `query_spawns` filters: `entry` 0 = any; the box is inclusive and all four zero = the whole map; a non-zero
  `spawn_mask` or `phase_mask` matches when `(row & mask) != 0`. Results are in ascending `id`.
- It returns the persistent spawn records a map loads when it is created, including `.npc add` and `.gobject add`
  spawns, excluding deleted ones, never temporary summons. A new spawn must be queryable by the time the GM
  command's reply arrives.
- Spawn ids are the ones `.npc delete <id>`, `.gobject delete <id>` and `.gobject move <id>` accept.
- `delete_spawn` removes the record so the spawn will not come back, and removes the live object from any loaded
  map. Deleting an id that does not exist succeeds.

Spawn: `{"id":N,"entry":N,"map":N,"x":F,"y":F,"z":F,"spawn_mask":N,"phase_mask":N}`.

```json
{"id":9,"op":"query_spawns","kind":"creature","map":0,"entry":31146,"min_x":-8900,"max_x":-8840,"min_y":580,"max_y":640}
{"id":9,"ok":true,"result":{"spawns":[{"id":250031,"entry":31146,"map":0,"x":-8870.5,"y":610.25,"z":96.1,"spawn_mask":1,"phase_mask":1}]}}
{"id":10,"op":"delete_spawn","kind":"creature","spawn_id":250031}
{"id":10,"ok":true,"result":{}}
```

## 6. Security

- **Off by default.** `TestControl.Enable = 0`. The port is for test servers only and must never be enabled on a
  server players use: it creates GM accounts and deletes data.
- **Loopback only.** `TestControl.Bind` defaults to `127.0.0.1:<port>`. The server refuses to start with a
  non-loopback bind unless `TestControl.AllowRemote = 1`. There is no TLS; across hosts, tunnel it (SSH).
- **Token.** `TestControl.Token` must be set (the server refuses to start with the port enabled and an empty
  token). The server compares it in constant time, answers a wrong token with `unauthorized` and closes the
  connection. Neither side logs the token or puts it in error messages. The harness reads it from
  `E2E_CONTROL_TOKEN`.
- **Limits.** Lines over 16 MiB close the connection. A server may limit connections and requests per connection.

## 7. Harness configuration

| Variable | Effect |
|---|---|
| `E2E_CONTROL_ADDR` | `host:port` of the control port. When set, the State and Spawns stores use it instead of `E2E_CHAR_DSN` and `E2E_WORLD_DSN`. |
| `E2E_CONTROL_TOKEN` | the token sent in `hello` |
| `E2E_AUTH_DSN` | Accounts stay SQL on it; set it to the empty string to send account operations to the control port too |
