//go:build !linux

package attachments

import (
	"context"
	"net"
)

func NewManagedScanner(context.Context, ScannerOptions) (*ClamdScanner, error) {
	return nil, ErrUnavailable
}
func verifyScannerPeer(net.Conn, int) error { return ErrUnavailable }
