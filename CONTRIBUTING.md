# Contributing to Usual Suspects

## Sending a change

- **A bug or an idea:** open an issue with what you saw, your Windows version, the output of `daybook.exe --version` and, for the
  window, the tab and view you were on. Do not paste command lines, host names or IP addresses you consider private.
- **A fix or a feature:** send Nbnec Uhjfy a patch or a pull request. Keep it to one change. Run `go vet ./...` and
  `go test ./...` in `window`, `ui`, `daybook` and `constable` first (in `constable`: `go vet -unsafeptr=false ./...`;
  in `daybook`: `go test -p 1 ./...`, because its startup test measures processor time);
  `daybook/tools/linux-gate.sh` checks the Linux build and needs WSL with Ubuntu. Say in the description what the change
  does and why.
- Larger changes (a new view, a new setting, a new file the program writes) are easier to accept if you open an issue first.

## Contributor agreement

By sending a contribution you agree to this: you keep the copyright in your contribution, and you grant Nbnec Uhjfy a
perpetual, worldwide, irrevocable, royalty-free right to use, modify and relicense it under any terms, including proprietary ones.
Everyone else receives your contribution under GPL-3.0-or-later, like the rest of Usual Suspects (see `LICENSE`).
