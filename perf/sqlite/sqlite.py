"""The SQLite side of the comparison. Started by main.go."""
import json, os, sqlite3, sys, threading, time

CUSTOMERS, ORDERS, CLAIMS, RELATIONS, NODES, WRITERS, EACH = 2000, 20000, 10000, 10000, 5000, 50, 0.5
folder = os.path.join(sys.argv[1], "sqlite")
os.mkdir(folder)
path = os.path.join(folder, "db")


def connect():
    db = sqlite3.connect(path, isolation_level=None, timeout=60, check_same_thread=False)
    # As durable as AUREX: every commit reaches the disk itself, which on macOS needs fullfsync.
    for p in ("journal_mode=WAL", "synchronous=FULL", "fullfsync=1", "checkpoint_fullfsync=1",
              "foreign_keys=1", "cache_size=-32768"):
        db.execute("PRAGMA " + p)
    return db


db = connect()
db.executescript("""
CREATE TABLE customers (id INTEGER PRIMARY KEY, name TEXT);
CREATE TABLE orders (id INTEGER PRIMARY KEY, customer INTEGER REFERENCES customers, ref TEXT, total INTEGER);
CREATE UNIQUE INDEX byname ON customers (name);
CREATE INDEX byref ON orders (ref);
CREATE INDEX bycustomer ON orders (customer);
CREATE VIRTUAL TABLE claims USING fts5 (subject, attribute, value);
CREATE TABLE relations (src TEXT, dst TEXT, rel TEXT, PRIMARY KEY (src, dst, rel)) WITHOUT ROWID;
""")


def pick(i, n):
    return i * 7919 % n


def order(i):
    return (i, i % CUSTOMERS, f"r{i % CUSTOMERS}", i % 997)


INSERT = "INSERT INTO orders VALUES (?, ?, ?, ?)"


def batch(n, sql, row):
    start = time.perf_counter()
    for i in range(0, n, 1000):
        db.execute("BEGIN IMMEDIATE")
        for j in range(i, min(n, i + 1000)):
            db.execute(sql, row(j))
        db.execute("COMMIT")
    return n / (time.perf_counter() - start)


def result(name, median=0, p99=0, rate=0, rows=0):
    return dict(Name=name, Median=median, P99=p99, Rate=rate, Rows=rows)


def measure(name, ask):
    times, rows, i, start = [], 0, 0, time.perf_counter()
    while i < 20 or time.perf_counter() - start < EACH:
        t = time.perf_counter_ns()
        n = ask(i)
        times.append((time.perf_counter_ns() - t) / 1e6)
        if i < 20:
            rows += n
        i += 1
    times.sort()
    return result(name, times[len(times) // 2], times[len(times) * 99 // 100], rows=rows)


def send(rs):
    print(json.dumps(rs), flush=True)


batch(CUSTOMERS, "INSERT INTO customers VALUES (?, ?)", lambda i: (i, f"c{i}"))
rate = batch(ORDERS, INSERT, order)
know = batch(CLAIMS, "INSERT INTO claims VALUES (?, ?, ?)",
             lambda i: (f"s{i // 10}", f"a{i % 10}", f"value number w{i} in group g{i % 100}"))
batch(RELATIONS, "INSERT OR REPLACE INTO relations VALUES (?, ?, 'r')",
      lambda i: (f"n{pick(i, NODES)}", f"n{(i * 104729 + i // NODES) % NODES}"))
send([result("Load 20,000 orders, 1,000 per transaction", rate=rate),
      result("Load 10,000 claims, 1,000 per transaction", rate=know)])

TRACE = """WITH RECURSIVE t (node, depth) AS (
  SELECT ?, 0 UNION SELECT dst, depth + 1 FROM t JOIN relations ON src = node WHERE depth < 3)
  SELECT node, min(depth) FROM t WHERE node <> ? GROUP BY node"""
last = ORDERS
updates = 0


def one(_):
    global last
    last += 1
    db.execute(INSERT, order(last))
    return 0


def update(i):
    global updates
    updates += 1
    # Orders that exist, and a new value each time, so that every update writes.
    if db.execute("UPDATE orders SET total = ? WHERE id = ?", (5000 + updates, ORDERS + 1 + i % 20)).rowcount != 1:
        sys.exit("an update changed nothing")
    return 0


for _ in sys.stdin:
    q = lambda sql, *args: len(db.execute(sql, args).fetchall())
    out = [
        measure("overhead", lambda i: q("SELECT 1")),
        measure("Find an order by primary key", lambda i: q("SELECT * FROM orders WHERE id = ?", pick(i, ORDERS))),
        measure("Find 10 orders by an indexed field",
                lambda i: q("SELECT * FROM orders WHERE ref = ? AND id < 20000", f"r{pick(i, CUSTOMERS)}")),
        measure("Join: 10 orders by customer name",
                lambda i: q("SELECT o.id, c.name FROM orders o JOIN customers c ON c.id = o.customer "
                            "WHERE c.name = ? AND o.id < 20000", f"c{pick(i, CUSTOMERS)}")),
        measure("Search 20,000 orders without an index",
                lambda i: q("SELECT * FROM orders WHERE total = ? AND id < 20000", pick(i, 997))),
        measure("Total of 20,000 orders", lambda i: q("SELECT sum(total) FROM orders WHERE id < 20000")),
        measure("Join 20,000 orders with customers, total by name",
                lambda i: q("SELECT c.name, sum(o.total) FROM orders o JOIN customers c ON c.id = o.customer "
                            "WHERE o.id < 20000 GROUP BY c.name")),
        measure("Count and total for each of 2,000 customers",
                lambda i: q("SELECT customer, count(*), sum(total) FROM orders WHERE id < 20000 GROUP BY customer")),
        measure("Follow relations 3 deep", lambda i: q(TRACE, *[f"n{pick(i, NODES)}"] * 2)),
        measure("Text search, 1 match",
                lambda i: q("SELECT * FROM claims WHERE claims MATCH ? ORDER BY rank LIMIT 10", f"w{pick(i, CLAIMS)}")),
        measure("Text search, best 10 of 100 matches",
                lambda i: q("SELECT * FROM claims WHERE claims MATCH ? ORDER BY rank LIMIT 10", f"g{pick(i, 100)}")),
        measure("Insert one order, synced to disk", one),
        measure("Update one order, synced to disk", update),
    ]
    conns, per = [connect() for _ in range(WRITERS)], 20

    def work(c, first):
        for i in range(per):
            c.execute(INSERT, order(first + i))

    threads = [threading.Thread(target=work, args=(c, last + 1 + w * per)) for w, c in enumerate(conns)]
    start = time.perf_counter()
    for t in threads:
        t.start()
    for t in threads:
        t.join()
    out.append(result("50 writers at once, each insert synced", rate=WRITERS * per / (time.perf_counter() - start)))
    last += WRITERS * per
    if db.execute("SELECT count(*) FROM orders").fetchone()[0] != last:
        sys.exit("some concurrent inserts were lost")
    for c in conns:
        c.close()
    send(out)
