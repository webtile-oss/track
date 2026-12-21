## Summary

- What changed and why?

## Checks

- [ ] Original work under MIT; any new Go dependency uses a permissive license (`make check-licenses`).
- [ ] `gofmt -s -l .` is clean and `go test ./...` passes with a scratch `TMPDIR`/`GOTMPDIR`.
- [ ] Installer changes (if any) pass `sh scripts/install_test.sh`.
- [ ] Docs updated where behavior, CLI flags, or MCP schemas changed.
