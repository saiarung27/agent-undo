# Security policy

oopsguard runs inside your coding agent's hook and keeps copies of your files and database backups on your machine, so security reports matter to us.

## Reporting a vulnerability

Please report it privately through GitHub: open the **Security** tab of this repository and choose **Report a vulnerability**. Please don't open a public issue for a security problem. If that button isn't there, open an issue that says only that you have a security report and want a private way to send it, with no details.

Include what you ran, what happened and, if you can, a small way to reproduce it. You'll get a reply within a few days, and a fix is released as soon as it's ready, with credit to you unless you'd rather not.

## What counts

- A way for a command, file or database to make oopsguard write, delete or restore outside the project folder.
- A restore that silently brings back the wrong content.
- Passwords or tokens saved in plain text by oopsguard (snapshots record the agent's command, with credentials replaced by `xxxxx`).
- A hook that lets a dangerous command through that it was configured to block (`OOPS_STRICT=1`).

## What oopsguard doesn't protect against

oopsguard is a safety net for accidents, not a sandbox. A determined attacker controlling your agent can delete the snapshot folder itself, run commands that the hook can't see, or reach files outside the project. The [design notes](DESIGN.md#1-threat-model) describe the threat model in detail.

Snapshots are stored unencrypted in your data folder (`~/.local/share/oops`, or `%LOCALAPPDATA%\oops` on Windows), readable only by your user. They contain the same files as your project, including `.env` files.
