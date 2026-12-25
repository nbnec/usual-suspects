package stream

import (
	"bufio"
	"encoding/json"
	"io"
	"net"
)

// Relay is the SSH forced command: it validates the first stdin line as a Request, forwards it to
// the socket, then copies stdin to the socket and the socket to stdout until either side ends.
// The first line must end with a newline; one without (stdin closed early) is rejected.
// A rejected first line returns an error wrapping ErrBadRequest.
func Relay(stdin io.Reader, stdout io.Writer, socket string) error {
	br := bufio.NewReaderSize(stdin, maxLine)
	line, err := br.ReadSlice('\n')
	if err == nil {
		_, err = ParseRequest(line)
	} else {
		err = ErrBadRequest
	}
	if err != nil {
		writeErr(stdout, err.Error())
		return err
	}
	conn, err := net.Dial("unix", socket)
	if err != nil {
		writeErr(stdout, "daybook is not running")
		return err
	}
	defer conn.Close()
	if _, err := conn.Write(line); err != nil {
		return err
	}
	done := make(chan error, 2)
	go func() { _, err := io.Copy(conn, br); done <- err }()     // nil on stdin EOF
	go func() { _, err := io.Copy(stdout, conn); done <- err }() // nil when the server closes
	return <-done
}

func writeErr(w io.Writer, msg string) {
	json.NewEncoder(w).Encode(Msg{Kind: "error", Msg: msg})
}
