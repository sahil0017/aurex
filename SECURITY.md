# Security

## Reporting a problem

Please do not open a public issue. Use **Security → Report a vulnerability** on the
GitHub page of this repository, which is private. Only the latest release gets fixes.

## What AUREX does not protect against yet

- **No logins.** Anyone who can access the database folder, or its socket, can read and
  change everything. Agent names are not checked. Sandboxing prevents mistakes, and does
  not stop someone who has access to the files.
- **No encryption** of the data on disk.
- **No network access.** The server listens only on a socket file. Do not forward that
  socket to a network.
