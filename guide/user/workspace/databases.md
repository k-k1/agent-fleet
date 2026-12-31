---
audience: "People who want to run tests that need a database in their workspace"
source_of_truth: "af-db --help, and the Console's Settings > Databases"
---

# Run database-backed tests

English | [日本語](databases.ja.md)

PostgreSQL and MySQL run inside your workspace. You need neither Docker nor an outside service, so tests that use a
database run right there.

## Overview

Use [`af-db`](../../ref/cli/af-db.md) to start a server as needed, create a database for the working copy, and get a connection URL. Agents can pass the URL to database-backed tests, or stop the server with `af-db down` before a memory-intensive build. The Console's **Databases** tab also supports inspecting, starting, and creating databases.

> [!NOTE]
> Agents receive instructions for `af-db` except in Cursor. For Cursor, give an explicit instruction such as "Set up PostgreSQL with `af-db`."

## Run tests against PostgreSQL

```sh
# Put DATABASE_URL into the current shell
eval "$(af-db env)"
go test -count=1 ./...

# Or hand it over under your project's own variable name
MY_DB_URL="$(af-db url)" go test -count=1 ./...
```

- The first run downloads, initialises and starts the server, so it can take a few minutes.
- **Each working copy gets one** database. Two sessions on the same working copy share it.
- The default URL connects over a unix socket. For a driver that needs TCP, such as JDBC, use `af-db url --tcp`.
- The ports are 5432 for PostgreSQL and 3306 for MySQL, the frameworks' own defaults, so connection strings need no change.

Stop the server when you are done.

```sh
af-db status   # state and port
af-db down     # stop
```

After 30 minutes without a connection, the server stops by itself.

## Use MySQL

MySQL 8.4 works the same way.

```sh
af-db up mysql
eval "$(af-db env mysql)"
```

- Only the shell that ran `eval "$(af-db env mysql)"` gets `AF_DB_URL_MYSQL` and `DATABASE_URL`.
- For the `go-sql-driver/mysql` form, use `af-db url mysql --format=go-dsn`.
- It keeps about 226 MB of memory resident (PostgreSQL about 47 MB).
- The first install downloads about 63 MB on x86_64 and about 909 MB on arm64 (about 147 MB once installed on arm64).

## Manage them from the Console

**⚙ Settings → Databases** shows their state and runs the actions without a terminal. It works only while the workspace
is running.

![The Databases tab. PostgreSQL 17 is running with two databases, the working copy's af_webshop_3f9a1c and scratch, each with its connection URL and Copy, Connect, Delete and Reset buttons; MySQL 8.4 is not installed and offers "Install and start"](../../assets/ws-databases-en-light.webp)

| Action | Behavior |
|---|---|
| Install and start / Start | Starts the engine, installing it first if needed. |
| Stop ▾ | Pick **Stop** or **Stop and remove data**. |
| Start with the workspace | Starts that engine every time the workspace starts. Off by default. |
| Socket / TCP | Switches the form of the URL you copy. |
| Copy | Copies that row's database URL. |
| Connect | Opens a shell session connected to that database with `psql` / `mysql`. |
| Create | Creates a database with a name you choose (`af-db create --db=<name>`). |
| Delete | Deletes one database with everything in it. Connections still open are cut. |
| Reset | Empties one database (drops and recreates it). |

- When the working copy's one database is not enough (a throwaway schema, a second one for the same working copy, one shared between sessions), use **Create**.
- A name takes lower-case letters, digits and `_`, must not start with a digit, and is at most 63 characters.
- **Start with the workspace** appears only for an engine that has been started at least once. A database uses memory even when idle, so it is off by default.

## Data retention

The data lives in your home (`~/.local/state/af-db`) and survives a stop and start of the workspace. It survives a
recreate too.

| Action | Data deleted |
|---|---|
| **Stop and remove data** (`af-db down --purge`) | **Every database on that engine**, including other working copies' and the ones created by name |
| **Delete** (`af-db drop --db=<name>`) | That one database |
| **Reset** (`af-db reset`) | The contents of that one database |
| Clean home | All of it ([Recreate the workspace](recreate.md)) |

To start one database over, use that row's **Reset**, not **Stop and remove data**.

### Durability and performance

| Option | Behaviour |
|---|---|
| (none) | PostgreSQL in your home flushes every commit to disk (`fsync`). MySQL does not: a workspace crash can lose the commits since its last flush, normally about one second. A normal stop preserves them. |
| `af-db up --durable` | Every commit is flushed to disk, on MySQL and on the working disk too. |
| `af-db up --no-durable` | PostgreSQL runs without `fsync`. Tests that commit often or create many databases run faster, but a crash can leave the server **unable to start, with every database on it lost**. Use it only for data you can recreate. |
| `af-db up --ephemeral` | The data goes on the working disk. Faster, but **gone when the workspace stops**. PostgreSQL runs without `fsync` there unless `--durable` is set. On a deployment without a working disk it stays in your home. |

An option takes effect when the server starts, so run `af-db down` first if it is running. It is remembered for later starts:
after `--no-durable`, a plain start stays without `fsync` until you run `af-db up --durable`.

## Commands

Every subcommand, option, URL form and exit status is in the [af-db reference](../../ref/cli/af-db.md).

`engine` is `postgres` (the default) or `mysql`. `--major` picks the major version (PostgreSQL 17 and MySQL 8.4 by
default).

`psql` and `mysql` are on `PATH` and connect with no arguments. A session opened after the engine started has `PGHOST`
and friends set, so `psql` opens that working copy's database, and MySQL opens with `mysql <name>`.

## Troubleshooting

### A build is killed for lack of memory

A database uses the workspace's memory even when idle. Stop it with `af-db down` before a heavy build
(`af-db down mysql` for MySQL).

### `af-db up mysql` exits with status 6

MySQL does not start when the workspace's memory limit is below 1 GiB. If PostgreSQL is running, stop it first with
`af-db down postgres`.

### `psql` does not connect

A shell opened before the server started does not have the connection variables. Use `af-db connect`, or open a new shell.

### Exit statuses

The [af-db reference](../../ref/cli/af-db.md#exit-status) lists what each exit status means.

## Related

- [Try AWS code against a local emulator](aws-emulator.md)
- [See your machine and its usage](machine.md)
- [Choose your toolchains](toolchains.md)
