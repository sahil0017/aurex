# The macOS app

A native app for looking through a database and changing it, in [ui/macos](../ui/macos).
It needs macOS 14 or later.

```sh
ui/macos/build.sh                 # needs Go and Apple's Command Line Tools, not Xcode
open ui/macos/build/AUREX.app
```

To keep it, drag `AUREX.app` to Applications. **Explore a Sample** on the first screen
makes a small database with something in every page.

## The window

It is laid out like other database tools: the objects in a tree at the left, open ones in
tabs, and a status bar with the connection, agent and branch.

| Object | What it shows |
|---|---|
| Dashboard | Totals, what needs review, the size of each collection, tasks and query activity |
| Review | Everything stale or contradicted, with what changed and the actions to settle it |
| Collections | Data, Structure and DDL. The tree also lists fields, types, keys and indexes |
| Claims, Decisions | Search them; see what each rests on, what rests on it, and its history; confirm, revise or withdraw it |
| Relations | A picture of what is connected. Click something to centre on it |
| Tasks and Agents, Branches | Assign tasks, add agents; create, switch, preview, merge and discard branches |
| Health | Verify storage, trust in each source, how queries were answered, and indexes that would have helped them |

A tab with its name in italics is replaced by the next object you open. Double-click the
tab, or edit something in it, to keep it. The branch and agent in the toolbar apply to
every tab.

The tabs, the text in query editors, filters and column widths are kept, and open again with
the database. If a database was open when the app quit, it opens when the app starts. Edits
to cells that were not saved are not kept, so the app asks before losing them.

## Editing data

Double-click a cell to edit it, or right-click it to set it to null. Changed cells are
highlighted until you save (⌘S), which saves all of them in one transaction, or discard
them. Click **unsaved** to see the statements that saving will run. **Add Row** and **Form** edit a whole record. Selected rows are deleted together, after
showing whether any knowledge rests on them.

The WHERE field takes any AQL condition. Click a heading to sort. Right-click a cell to
filter by its value; each filter appears above the records until you remove it.

- **Following references:** the arrow in a cell goes to the record it refers to. Right-click
  a record to list those that refer to it. A button above the records goes back.
- **Long values:** press Space, or the button at the right of the toolbar, to see the whole
  value of the chosen cell beside the records and edit it there. JSON can be set out in lines.
- **Importing:** choose **Import CSV** in the ⋯ menu, or copy rows in a spreadsheet and paste
  them on the records. Columns are matched to fields by name, and rows that do not fit are
  pointed out. All rows are added in one transaction; if the database refuses one, such as
  for a key that exists, none are added.
- **Exporting:** the same menu writes all the records that match the filters to a CSV file.

## The query tool

⌘T opens an editor, and F5 or ⌘↩ executes everything in it, or the selection. Right-click
a collection for ready-made scripts. **Stop** (⌘.) ends a query that takes too long; the
statement that was running changes nothing. A page that is slow to load can be stopped from
the status bar.

**Save** (⌘S) keeps a query under a name in the sidebar, for that database on this Mac. Its
menu saves to an `.aql` file instead, or opens one.

- **Data Output** has a table for each result, and exports CSV.
- **Messages** has what each statement reported, and errors. A syntax error is also marked
  where it is.
- **Explain** draws the plan step by step, marks the slowest step and any that reads every
  record, and suggests indexes. **Explain and Run** adds counts and times.
- **History** keeps the last 100 queries. Double-click one to use it again.
- **Tab** completes the first word suggested.

Each editor has a session of its own. While one has a transaction open, nobody else can
write; it is rolled back after 30 seconds without activity. **Begin Concurrent**, in the menu of
**Begin**, starts one that [stops nobody](aql.md#working-at-the-same-time), and may be idle for
10 minutes. Its commit may ask you to run it again, if others changed what it depends on.

## Working with knowledge

- **⌘K goes to anything:** a page, claim, collection, entity, branch or action. Type part
  of its name, or an id such as `k12`.
- **Review** puts contradicting claims side by side. For a stale claim it shows what its
  basis was and what it became. A claim that rests on another stale one waits until that
  one is settled, as AQL requires.
- **Reasoning Map**, in a claim's details, draws what it rests on to the left and what
  rests on it to the right. Click a claim to centre on it.
- **Look Back** shows what was known at an earlier time. Nothing can be changed there, and
  records are shown as they are now, since they keep no history.

## Sharing the database

While the app has a database open, shells and AI agents can use it too: run
`aurex-cli -db DIR` or its `mcp` form as usual. If a server is already running for the
database, the app connects to that instead.

If the app started the server, quitting the app or closing the database stops it, and
disconnects the others. To keep agents connected regardless, run `aurex-cli -db DIR serve`
yourself and open the app afterwards.

Changes by others appear within about a second, or up to 30 seconds in a large database that
is written to all the time, so that reloading does not get in your way. Refresh shows them at once. The app watches the log files, which
change with every commit, so it runs no queries while nothing happens.

## Limits

- It shows one database at a time.
- Lists of claims show the best 500, and relations the nearest 80. Searching reaches the rest.
- If two people edit the same cell, the last to save wins. Other cells are left alone.
- A record's primary key cannot be edited. To change a collection's fields, use `ALTER
  COLLECTION` in a query.
- An agent is chosen, not signed in. See the [roadmap](roadmap.md).
- The app is not signed by an Apple developer account, so another Mac will refuse to open
  a copy until it is allowed in System Settings.

- Stopping cannot interrupt a change that is already being saved, or one that is waiting for
  someone else's transaction to end.
- Importing only adds records. It does not change those that exist.

## How it is built

`Core` talks to the database and has no interface; `App` is SwiftUI. The app contains
`aurex-cli` and starts it with `-attached serve`, which stops when the app goes away,
even in a crash. Text that is typed into a form is sent as [parameters](aql.md#parameters),
never as AQL.

The pages share a session, and each query editor has another. A transaction typed into an
editor therefore cannot pick up changes made elsewhere, or be rolled back by their errors.

```sh
ui/macos/build.sh test              # Core, against a real database
ui/macos/build.sh snapshot DB OUT   # makes changes in DB, and saves a picture of every page
```

The second changes the database, so give it a copy.
