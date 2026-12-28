# Security

## Reporting a problem

Please do not open a public issue. Use **Security → Report a vulnerability** on the
GitHub page of this repository, which is private. Only the latest release gets fixes.

## What AUREX does not protect against yet

- **Whoever can access the database folder**, or its socket, can read and change
  everything, as any agent. Logins apply only to the network. An encryption key keeps the
  files private from someone who does not have the key, but not from a running server's
  own user.
- **Changed files.** Encryption hides data. It does not prove that nobody altered it.
- **Agents that are not sandboxed** can read and change all data, also over the network.
  A sandboxed one can read everything, and write only to branches it created.
- **Overload from the network.** `LIMIT AGENT` holds back an agent that has logged in. Do
  not open the port to the whole internet; use a firewall or a private network.

- **The web page is not encrypted.** It answers only to `localhost`, but a program can claim to use
  that name. With Docker, publish its port as `127.0.0.1:7879:7879`, so that only your computer
  reaches it.

## How the network is protected

Connections always use TLS 1.3. The server's certificate is its own, and clients accept
only the one whose fingerprint is in their address. Tokens are 256 random bits, stored
only as hashes. Tokens, limits and backups can be managed only through the socket, never
over the network. The address holds the token, so treat it like a password. A token from
`CREATE TOKEN TO COPY` can do nothing but copy the database, but that is everything in it,
including all tenants and the server's private key.

A token from `CREATE TOKEN TO HOST TENANTS` is the exception to managing things only through the socket.
Whoever has it can read, change, limit and drop every tenant that the database holds for others, and make
tokens for them. It reaches nothing else. The database that uses it stores it, also in its backups, so
protect those files or [encrypt](docs/connecting.md#encryption) them.

The servers of a cluster know each other by a secret, which is in the addresses that `cluster` prints
and in the file `CLUSTER` in each folder. Whoever has it can copy everything and take part in choosing the
leader.
