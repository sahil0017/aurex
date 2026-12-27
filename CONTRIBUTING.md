# Contributing

Bug reports and pull requests are welcome. For a larger change, open an issue first, so
that we can agree on the approach. [Design decisions](docs/decisions.md) explains why
things are as they are.

Before sending a change:

```sh
gofmt -l .                   # should print nothing
go vet ./...
go test ./...
go test -race -short ./...
```

- Add a test that fails without your change.
- Changes to storage need crash tests. See `core/engine` for examples.
- AUREX has no dependencies outside Go's standard library. Please keep it that way.
- Update the documentation in the same change.

Contributions are accepted under the [Apache 2.0 license](LICENSE).
