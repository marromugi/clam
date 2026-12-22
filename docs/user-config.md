# Your own config (~/.clam)

clam.json lives in the repository and is shared by the team. What is each person's own, such as the VM's memory or an extra MCP server, goes in `~/.clam/config.json`, which clam lays over clam.json. The records clam writes for each person are kept in `~/.clam/` too. Secret values go in neither: they are kept in the macOS keychain. The code is `cmd/clam/userconfig.go` and `host/userdir`.

## Where things are

| Path | Written by | What it holds |
| --- | --- | --- |
| `~/.clam/config.json` | its user | a config in clam.json's shape; `clam schema`'s JSON Schema applies to it as it is |
| `~/.clam/approved/` | `clam approve`, and the check before a start | what each clam.json was last approved as ([Approval](configuration.md#approval)) |
| `~/.clam/audit/` | the gateway's record | each sandbox's audit record ([usage.md](usage.md)) |

`~/.clam` is under `os.UserHomeDir()`, and made with mode 0700.

### Records in `~/Library/Application Support/clam`

`approved/` and `audit/` found in `os.UserConfigDir()/clam/` (`~/Library/Application Support/clam/`) are moved to `~/.clam/`, each the first time it is used:

- With no `~/.clam/<name>` and one in the old place, the folder is moved whole with `rename`. The old `clam/` is then removed if it is empty.
- With `~/.clam/<name>` already there, nothing is moved. What is left in the old place stays there, unread.
- A `rename` moves all or nothing. When it fails, the command fails naming both paths and the reason, and says to move it by hand; nothing has moved, so the next run tries again. When another clam running at the same time moved it first, that one is used.

## How it is laid over

The base is the clam.json clam chooses ([Which clam.json is read](configuration.md#which-clamjson-is-read): `-config`, `-dir`, `-repo`, `./clam.json`), and `~/.clam/config.json` is laid over it. With no `~/.clam/config.json`, clam.json alone is the config; with no clam.json, `~/.clam/config.json` alone is. `-config ''` reads no clam.json, and still reads `~/.clam/config.json`.

How a field is laid over depends on its kind:

- **A single value**: the user's value replaces it.
- **A named set**: matched by name; the user's entry replaces the one of the same name whole, and the others are added.
- **A list**: the user's entries go after clam.json's, as written. An entry that is then there twice reads as if clam.json had it twice (`tools` refuses it; a repeated rule does nothing more).
- **An object of fields**: each field inside it is laid over by its own rule.

Every field may be overridden.

| Field | Rule |
| --- | --- |
| `$schema` | single value (clam does not read it) |
| `image` | single value |
| `pidsMax` | single value |
| `memoryMiB` | single value |
| `env` | named set, by variable name |
| `rules` | list |
| `presets` | list |
| `credentials` | named set, by `name`. One replaced keeps its place; a new one goes after. The same `name` twice in the user's file is refused |
| `repo` | object of fields |
| `repo.host` | single value |
| `repo.kind` | single value |
| `repo.token` | single value: one of `fromEnv` and `from`, so replaced whole |
| `privateHosts` | list |
| `allow` | object of fields |
| `allow.urls` | list |
| `allow.hosts` | list |
| `mcpServers` | named set, by server name; a server's own `rules` and `credentials` are replaced with it |
| `tools` | list |
| `gcloud` | object of fields |
| `gcloud.apis` | list |
| `claude` | object of fields |
| `claude.provider` | single value: its `type` decides its shape, so replaced whole |
| `claude.managedSettings` | single value; a relative path is from the folder of the file that sets it |
| `claude.managedClaudeMd` | single value; a relative path is from the folder of the file that sets it |
| `claude.copyUserConfig` | single value |

A `null` in the user's file replaces a single value, so clam's default applies. A `null` entry of a named set replaces that entry with `null` (in `env` an empty value; in `mcpServers` it fails to read). A named set, list or object of fields that is itself `null` adds nothing.

With `-repo`, which clam.json is read is decided by that clam.json's own `repo`. The `repo` that results from laying over is the one used to clone and push.

## Approval

Only clam.json needs approval. `~/.clam/config.json` is outside every sandbox and written by its user, so it is not approved. What is approved, and the changes shown, are clam.json's alone, not the result of laying over.

The agent VM gets two volumes, the workspace's copy and the home, and no folder of the host is mounted (`startVM` in `host/sandbox/sandbox.go`). `~/.clam` goes into the copy only when clam runs in a folder that holds it, such as `~`. Even then it is a copy, so the agent cannot change the host's `~/.clam`.

## Reading and errors

1. `~/.clam/config.json` is read alone, in clam.json's shape. An unknown field, a key twice, an MCP server with no `type` and the like fail here, and the error starts with the path of `~/.clam/config.json`.
2. It is laid over clam.json as above.
3. The result is read as clam.json is. An error here may need both files to happen, such as `gcloud.apis` with no `gcloud` in `tools`; it starts with `<clam.json's path> + <~/.clam/config.json's path>:`, or with `~/.clam/config.json`'s path alone when there is no clam.json.

## Which file a value came from

While laying over, clam records the values that came from the user's file. `configFile.origin(field)` says where the value of `field` came from:

- `fromUser`: `~/.clam/config.json`
- `fromRepo`: clam.json
- `fromDefault`: written in neither, or set back to clam's default by a `null` in the user's file

`field` is the name used in clam.json, joined with dots:

- a single value or an object of fields: `memoryMiB`, `repo.host`, `claude.provider`
- an entry of a named set: `env.LANG`, `mcpServers.docs`, `credentials.github-api`
- an entry of a list, by its place after laying over: `rules.3`, `allow.hosts.0`

A named set or list itself (`env`, `rules`) is `fromUser` when the user's file writes it, even empty. An object of fields (`repo`, `claude`) is `fromUser` when any field in it came from the user's file. An entry of a named set answers only to its own whole path: `env`'s `A.B` is `env.A.B`, never `env.A`.
