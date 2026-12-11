# Changelog

## 0.1.0 (unreleased)

First public release.

- Snapshots the project before every shell command an agent runs, in Claude Code, Codex, Cursor and Gemini CLI. Read-only commands are skipped.
- `oops` restores the latest change, `oops restore N` any snapshot, `oops redo` undoes a restore.
- Database backups before destructive commands for Postgres, MySQL, MariaDB, SQLite and MongoDB, restored with `oops db restore N`.
- Copy-on-write snapshots on APFS, btrfs and XFS; a stat cache so an unchanged project costs one directory walk.
- Passwords and tokens in commands are replaced by `xxxxx` before anything is saved.
- Linux, macOS, Windows and FreeBSD, amd64 and arm64.
