# Search by meaning

Start a database, if you have not yet:

```sh
docker run -d --name mydb --restart unless-stopped -v mydb:/data sahil0012/aurex
```

This uses the [Python client](../../clients/python/aurex.py). See
[the shop tutorial](2-python-app.md) for how to run a Python program with the database.

Give each claim an embedding from a model of your choice, then search with an embedding of the
question. AUREX compares embeddings, and does not make them: `embed` stands for your model, and must return a list of numbers:

```python
import aurex

db = aurex.connect("/data")

notes = {"nova": "Customers wait too long for support",
         "vega": "The new office has a good view"}
for subject, text in notes.items():
    db.execute("REMEMBER $s.note = $text EMBEDDING $v", s=subject, text=text, v=embed(text))

question = "Are people unhappy with the service?"
for claim in db.rows("RECALL * NEAR $v WHERE confidence > 0.5 LIMIT 3", v=embed(question)):
    print(claim["id"], claim["claim"])
```

Add `MATCHING "support"` to use words and meaning together. Use the same model for claims and
questions. A question about claims like an existing one needs no model: `RECALL * NEAR k12;`.
