# A Python app in Docker

Start a database, if you have not yet:

```sh
docker run -d --name mydb --restart unless-stopped -v mydb:/data sahil0012/aurex
```

A small shop that keeps its orders in AUREX. Make a folder with these two files.

`app.py`:

```python
import aurex

with aurex.connect("/data") as db:
    if not any(c["collection"] == "products" for c in db.rows("INSPECT COLLECTIONS")):
        db.execute("""
            CREATE COLLECTION products WITH SCHEMA {
              id: INT PRIMARY KEY, name: TEXT NOT NULL, stock: INT };
            CREATE COLLECTION sales WITH SCHEMA {
              id: INT PRIMARY KEY, product: INT REFERENCES products, quantity: INT };
            INSERT INTO products { id: 1, name: "Anvil", stock: 5 }""")

    def sell(sale, product, quantity):
        stock = db.rows("BEGIN; FIND stock IN products WHERE id = $1", product)[0]["stock"]
        if stock < quantity:
            db.execute("ROLLBACK")
            return "not enough stock"
        db.execute("""
            UPDATE products SET stock = $left WHERE id = $product;
            INSERT INTO sales { id: $sale, product: $product, quantity: $quantity };
            COMMIT""", left=stock - quantity, product=product, sale=sale, quantity=quantity)
        return "sold"

    try:
        print(sell(1, 1, 1))
        print(sell(2, 1, 9))
    except aurex.AurexError as e:   # for example, when sale 1 exists already
        print("refused:", e)
    print(db.rows("FIND name, stock IN products"))
```

`Dockerfile`:

```dockerfile
FROM python:3-alpine
WORKDIR /app
ADD https://raw.githubusercontent.com/sahil0017/aurex/main/clients/python/aurex.py .
COPY *.py ./
CMD ["python", "app.py"]
```

Build it, and run it with the database's volume:

```sh
docker build -t shop .
docker run --rm -v mydb:/data shop
```

```text
sold
not enough stock
[{'name': 'Anvil', 'stock': 4}]
```

The stock and the sale change together or not at all. Run it again, and the first sale is
refused, because its id is taken. The error also undoes the change to the stock:

```text
refused: a record with id = 1 already exists
the transaction was rolled back
[{'name': 'Anvil', 'stock': 4}]
```
