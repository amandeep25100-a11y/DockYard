# Example applications

These directories are real Git repositories created locally by
`scripts/make-examples.sh`. Dockyard clones them from the filesystem, so the
demonstrations use genuine commits, genuine builds and genuine containers
without needing a GitHub account.

| Repository | Language | Purpose |
| --- | --- | --- |
| `go-api` | Go | successful deploy, versioned rollback, CPU workload |
| `node-api` | Node.js | successful deploy, versioned rollback |
| `python-api` | Python | successful deploy through Procfile detection |
| `broken-go` | Go | real compile failure, previous deployment preserved |

Both `go-api` and `node-api` expose `/version`, which is how the demo verifies
that a rollback actually changed the code served to users.
