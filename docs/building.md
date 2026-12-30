# Building from source

`source.zip` in the release is `git archive` of the exact commit the release was built from. That commit's short hash is in
the name of the release folder.

You need Go 1.27.1 or a later 1.27.x. The first build downloads the Go modules listed in each `go.mod`, and `go.sum` checks
them. Once they are in Go's module cache, set `GOPROXY=off` to build offline.

## The release script

`tools\release.ps1` produced the release. It builds from `git archive HEAD`, so it needs a git checkout, not only the
extracted `source.zip`. It sets `GOPROXY=off`, so first download the modules: run
`go -C .\<module> mod download` for `window`, `ui`, `daybook` and `constable`. It builds every program
twice, in separate folders with separate caches, and fails unless all
SHA-256 hashes match. Then it runs `go vet` and `go test` on the exported source. It also looks for private identifiers from a
list that is not published; without that list it skips the check and says so.

## One program by hand

Run this in PowerShell 7, in the extracted source. Replace `<id>` with the hash from the release folder's name:

```powershell
$env:GOTOOLCHAIN = 'local'; $env:CGO_ENABLED = '0'; $env:GOOS = 'windows'; $env:GOARCH = 'amd64'
go -C .\daybook build -trimpath -buildvcs=false -ldflags "-s -w -buildid= -X main.version=0.4.0+<id>" -o "$PWD\daybook.exe" .
```

The other programs use the same command with these parts changed:

| Program | `-C` | Package | Also |
|---|---|---|---|
| `usualsuspects.exe` | `.\window` | `.` | add `-H windowsgui` at the end of `-ldflags` |
| `constable.exe` | `.\constable` | `.` | |
| `whodunit.exe` | `.\daybook` | `./cmd/whodunit` | |
| `daybook` for Linux | `.\daybook` | `.` | `$env:GOOS = 'linux'`, and `-o "$PWD\daybook-linux"` |

`-o` takes a full path here, because `-C` makes a relative one land inside the module's folder. The Linux file needs another
name because a folder called `daybook` is already there; rename it to `daybook` when you copy it into `deploy`.

With the same Go version and modules the files should be identical to the released ones. Only the release script checks that
for you.
