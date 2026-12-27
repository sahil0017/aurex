# AUREX

A database for AI agents. It stores what agents believe together with the evidence and
reasoning behind it, and notices when that reasoning no longer holds.

- **Knowledge with evidence:** claims have a source, a confidence and premises. When a
  premise changes, everything that rests on it is marked stale.
- **Branches:** agents work in isolation, then merge with checks for contradictions.
- **Resumable tasks:** checkpoints are saved together with what was learned.
- **Typed records:** collections with schemas, references, indexes and totals.
- **MCP server** built in, for connecting AI agents.

**This is an early preview.** The file format may still change. There are no logins,
encryption or network access yet: clients connect through a socket file in the volume.

## Start

```sh
docker run -d --name mydb --restart unless-stopped -v mydb:/data sahil0012/aurex
docker exec -it mydb aurex-cli -db /data
```

Then, in the shell:

```
REMEMBER acme.revenue = 12 SOURCE "annual report";
REMEMBER acme.outlook = "good" DERIVED FROM k1;
REVISE k1 TO 7 BECAUSE "restated";
RECALL acme INCLUDE STALE;
```

The outlook is now marked stale, because what it was based on changed. Type `HELP;` for
the language.

## Connect your app

Mount the same volume in your app's container, and use the
[Python or Node client](https://github.com/sahil0017/aurex/blob/main/docs/connecting.md):

```sh
docker run -v mydb:/data myapp
```

The app must run as root or user id 1000. Use a named volume, as above: a folder on a Mac
does not work, and programs outside Docker on a Mac cannot connect.

## Connect an AI agent

```sh
docker exec mydb aurex-cli -db /data -c 'REGISTER AGENT researcher SANDBOXED'
docker exec -i mydb aurex-cli -db /data -agent researcher mcp
```

The second command is the one to give your MCP client.

## Tags

`latest`, and one for each version, such as `0.1.0`. Both are for `amd64` and `arm64`. The
same images are at `ghcr.io/sahil0017/aurex`.

## More

[Source and documentation](https://github.com/sahil0017/aurex) ·
[AQL reference](https://github.com/sahil0017/aurex/blob/main/docs/aql.md) ·
[Report a problem](https://github.com/sahil0017/aurex/issues) ·
Apache 2.0 license
