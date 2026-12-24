// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

//go:build linux && (amd64 || arm64)

package sandbox

import (
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestListenersIn takes only the app's own listening sockets that a connection to loopback reaches.
func TestListenersIn(t *testing.T) {
	table := filepath.Join(t.TempDir(), "tcp")
	require.NoError(t, os.WriteFile(table, []byte(`  sl  local_address rem_address   st tx_queue rx_queue tr tm->when retrnsmt   uid  timeout inode
   0: 0100007F:0BB8 00000000:0000 0A 00000000:00000000 00:00000000 00000000  1000        0 11 1 0 100 0 0 10 0
   1: 00000000:0BB9 00000000:0000 0A 00000000:00000000 00:00000000 00000000  1000        0 12 1 0 100 0 0 10 0
   2: 0501A8C0:0BBA 00000000:0000 0A 00000000:00000000 00:00000000 00000000  1000        0 13 1 0 100 0 0 10 0
   3: 0100007F:0BBB 00000000:0000 0A 00000000:00000000 00:00000000 00000000     0        0 14 1 0 100 0 0 10 0
   4: 0100007F:0BBC 00000000:0000 0A 00000000:00000000 00:00000000 00000000  1000        0 99 1 0 100 0 0 10 0
   5: 0100007F:0BBD 0100007F:9C40 01 00000000:00000000 00:00000000 00000000  1000        0 15 1 0 100 0 0 10 0
`), 0o600))
	ports, err := listenersIn(table, map[string]int{"11": 1, "12": 1, "13": 1, "14": 1, "15": 1}, 1000)
	require.NoError(t, err)
	// loopback and every address; not another address, another account's, another process's, nor a connection
	assert.Equal(t, []int{3000, 3001}, ports)
}

// TestHeldConn finds the process holding the accepted socket of a connection, once accepted, and only for that pair
// and that account, also through a listener taking IPv4 on IPv6; a process it can't read proves nothing.
func TestHeldConn(t *testing.T) {
	for _, tc := range []struct{ name, listen, dial, host string }{
		{"tcp4", "tcp4", "tcp4", "127.0.0.1"},
		{"tcp6", "tcp6", "tcp6", "::1"},
		{"dual", "tcp", "tcp4", "127.0.0.1"}, // accepted as ::ffff:127.0.0.1
	} {
		t.Run(tc.name, func(t *testing.T) {
			addr := net.JoinHostPort(tc.host, "0")
			if tc.name == "dual" {
				addr = "[::]:0"
			}
			l, err := net.Listen(tc.listen, addr)
			if err != nil {
				t.Skip("no loopback for", tc.name)
			}
			defer l.Close()
			_, port, err := net.SplitHostPort(l.Addr().String())
			require.NoError(t, err)
			c, err := net.Dial(tc.dial, net.JoinHostPort(tc.host, port))
			require.NoError(t, err)
			defer c.Close()
			app, peer := tcpAddrPort(c.RemoteAddr()), tcpAddrPort(c.LocalAddr())
			self := []int{os.Getpid()}
			assert.Zero(t, heldConn(self, os.Getuid(), app, peer), "not accepted yet")
			accepted, err := l.Accept()
			require.NoError(t, err)
			defer accepted.Close()
			assert.Equal(t, os.Getpid(), heldConn(self, os.Getuid(), app, peer))
			assert.Zero(t, heldConn(self, os.Getuid()+1, app, peer), "another account's")
			assert.Zero(t, heldConn(self, os.Getuid(), app, netip.AddrPortFrom(peer.Addr(), peer.Port()+1)), "another connection")
			assert.Zero(t, heldConn(nil, os.Getuid(), app, peer), "no process of the app")
			assert.Zero(t, heldConn([]int{1, os.Getpid()}, os.Getuid(), app, peer), "a process it can't read") // tests never run as root
		})
	}
}
