package main

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"time"

	"golang.org/x/sys/windows"
)

const logRotateAt = 5 << 20

// openLog sends stderr (and the runtime's panic output, which goes to the STD_ERROR_HANDLE) to DataDir\daybook.log.
// A log of 5 MiB or more is moved to daybook.log.1 at start, replacing the previous one.
// shortcut: rotation only at start; a run that logs more than that grows the file until the next restart.
func openLog(cfg Config) (io.Closer, error) {
	if err := os.MkdirAll(cfg.DataDir, 0o750); err != nil {
		return nil, err
	}
	f, err := openLogFile(filepath.Join(cfg.DataDir, "daybook.log"))
	if err != nil {
		return nil, err
	}
	if err := windows.SetStdHandle(windows.STD_ERROR_HANDLE, windows.Handle(f.Fd())); err != nil {
		f.Close()
		return nil, err
	}
	os.Stderr = f
	return f, nil
}

// openLogFile rotates p and opens it for appending. A failed rename (the old log held open, say) keeps
// appending to p and says so in it, rather than leaving the collector without a log.
func openLogFile(p string) (*os.File, error) {
	var rotErr error
	if fi, err := os.Stat(p); err == nil && fi.Size() >= logRotateAt {
		rotErr = os.Rename(p, p+".1")
	}
	f, err := os.OpenFile(p, os.O_WRONLY|os.O_CREATE|os.O_APPEND, 0o640)
	if err != nil {
		return nil, err
	}
	if rotErr != nil {
		fmt.Fprintln(f, "daybook: log rotate failed, appending:", rotErr)
	}
	return f, nil
}

// configErrLog is where a failed daybook.conf load is written: LoadConfig fails before openLog runs, so the error would
// otherwise reach only a stderr nobody reads under Task Scheduler. A variable so a test can point it elsewhere.
var configErrLog = DaybookDir + `\daybook.log`

// logConfigError appends one line, the time and the error, to configErrLog. It never creates the folder (the installer
// owns its access list); a missing folder or any failure is silent, since the caller exits non-zero anyway.
func logConfigError(err error) {
	f, ferr := openLogFile(configErrLog)
	if ferr != nil {
		return
	}
	defer f.Close()
	fmt.Fprintf(f, "%s daybook: %v\n", time.Now().Format(time.RFC3339), err)
}
