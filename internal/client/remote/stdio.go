package remote

import (
	"fmt"
	"io"
	"net"
)

// DialStdio is `seagull dial-stdio`: it connects to the serve socket and
// copies stdin to it and its output back to stdout until either side closes.
// An ssh:// attach runs it on the server host, so it writes nothing else to
// stdout.
func DialStdio(socket string, stdin io.Reader, stdout io.Writer) error {
	conn, err := net.Dial("unix", socket)
	if err != nil {
		if hint := accessHint(socket, err); hint != nil {
			return fmt.Errorf("dial-stdio: %w", hint)
		}
		return fmt.Errorf("dial-stdio: %w (is `seagull serve` running?)", err)
	}
	defer conn.Close()
	// Whichever direction ends first ends the relay; the deferred Close
	// unblocks the other. A half-open relay would leave the server's side
	// (and this process) behind.
	done := make(chan error, 2)
	go func() {
		_, err := io.Copy(conn, stdin)
		done <- err
	}()
	go func() {
		_, err := io.Copy(stdout, conn)
		done <- err
	}()
	return <-done
}
