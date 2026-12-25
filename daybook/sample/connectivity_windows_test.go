package sample

import "testing"

// TestConnectivityLive reads the live manager twice. The value is not asserted: offline is a legitimate reading.
func TestConnectivityLive(t *testing.T) {
	for range 2 {
		if _, err := connCOM.read(); err != nil {
			t.Fatal(err)
		}
	}
}
