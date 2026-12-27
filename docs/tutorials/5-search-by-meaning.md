# Search by meaning

Start a database, if you have not yet:

```sh
docker run -d --name mydb --restart unless-stopped -v mydb:/data sahil0012/aurex
```

## With a local model

If [Ollama](https://ollama.com) runs on your computer, get a small model for embeddings with
`ollama pull all-minilm`. Then, in the shell (`docker exec -it mydb aurex-cli -db /data`):

```sql
EMBED WITH "all-minilm" AT "http://host.docker.internal:11434";
REMEMBER nova.note = "Customers wait too long for support";
REMEMBER vega.note = "The new office has a good view";
RECALL * NEAR "Are people unhappy with the service?" LIMIT 1;
```

Without Docker, leave out `AT` and the address. `INSPECT MODEL` shows whether claims still wait
for the model, and why.

## With your own embeddings

Use this in another database, or after `EMBED WITH NONE` in one that has no embeddings yet, since
those from different models cannot be compared.

This uses the [Python client](../../clients/python/aurex.py). See
[the shop tutorial](2-python-app.md) for how to run a Python program with the database.

Give each claim an embedding from a model of your choice, then search with an embedding of the
question. `embed` stands for your model, and must return a list of numbers:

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
