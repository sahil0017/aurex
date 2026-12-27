# A worker that survives a crash

Start a database, if you have not yet:

```sh
docker run -d --name mydb --restart unless-stopped -v mydb:/data sahil0012/aurex
```

This worker reads ten pages. It saves each finding together with its progress, so it never
loses a page or reads one twice. It uses the image from [the shop tutorial](2-python-app.md). Save it as `worker.py` in the
same folder:

```python
import sys
import aurex

TITLE = "Read the Orion report"

with aurex.connect("/data") as db:
    tasks = [t for t in db.rows("INSPECT TASKS") if t["title"] == TITLE]
    if not tasks:
        db.execute("ASSIGN TASK $1 TO user", TITLE)
        tasks = [t for t in db.rows("INSPECT TASKS") if t["title"] == TITLE]
    task = tasks[0]["task"]
    if tasks[0]["state"] == "done":
        sys.exit("already done")

    saved = db.rows(f"RESUME {task}")
    page = int(saved[0]["checkpoint"]) if saved else 0
    print("starting after page", page)
    while page < 10:
        page += 1
        if page == 7 and "crash" in sys.argv:
            sys.exit("crashed on page 7")
        db.execute(f"""
            BEGIN;
            REMEMBER orion.finding HAS $finding SOURCE $source;
            CHECKPOINT {task} STATE $page;
            COMMIT""", finding=f"something on page {page}", source=f"report, page {page}", page=str(page))
    db.execute(f'COMPLETE {task} RESULT "10 pages read"')
    print("finished,", len(db.rows("RECALL orion.finding")), "findings")
```

Rebuild the image to include it. Let it fail once, then run it again:

```sh
docker build -q -t shop .
docker run --rm -v mydb:/data shop python worker.py crash
docker run --rm -v mydb:/data shop python worker.py
```

```text
starting after page 0
crashed on page 7
starting after page 6
finished, 10 findings
```
