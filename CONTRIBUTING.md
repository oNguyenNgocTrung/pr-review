# Contributing

## Build and test

You need Go 1.25 or later and git 2.45 or later.

```bash
make test    # run the tests
make check   # the checks a pull request must pass
```

Run both before you open a pull request.

To try your build, run the command from the clone:

```bash
go run ./cmd/pr-review
```

With no arguments it prints its usage. `pr-review run` on a real pull request uses your Claude plan.

## Tests

- Tests never call Claude or GitHub, so they cost nothing and need no login. They use a fake Claude, a fake GitHub API and local git repositories. Keep it that way in new tests.
- Test what a user sees: files written, lines printed, requests made, and exit codes. Prefer running the command with arguments over testing its internals.
- A bug fix comes with a test that fails without it.

## Rules

- Write everything in English: code, comments, documentation, test names, commit messages and pull requests. The one exception is test data that needs another language, for example to test the Review language.
- Never use the name of a real repository, organisation or person in fixtures or examples. Use placeholders such as `acme/app` and `acme/api`.
- Never commit a token, a real Transcript or code from another repository.
- Use the words in [CONTEXT.md](CONTEXT.md) with the meanings given there. When you add a term, add it there too.
- When you change a flag, a setting or a default, change [README.md](README.md) in the same pull request.
