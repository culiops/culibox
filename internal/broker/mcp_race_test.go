package broker

import (
	"net/http"
	"sync"
	"testing"
)

// SetMCP may run while the broker serves (culibox serve calls it right after
// the listeners start): an unauthenticated POST /v1/mcp/x reads the wiring on
// its first line, before any auth. Under -race, this fails if the wiring is
// plain fields written without a lock.
func TestMCPSetMCPWhileServing(t *testing.T) {
	e := mcpSetup(t, map[string]SessionView{"claude-3": mcpSessionView()}, nil)
	stop := make(chan struct{})
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		for {
			select {
			case <-stop:
				return
			default:
				e.b.SetMCP(e.src, e.up.client)
			}
		}
	}()
	for i := 0; i < 300; i++ {
		// No token: refused (401) or, before the first SetMCP, 404; never a panic.
		if w := mcpCall(e.b, http.MethodPost, "/v1/mcp/x", "", fromBox(testBox)); w.Code != http.StatusUnauthorized && w.Code != http.StatusNotFound {
			t.Fatalf("unauthenticated: %d", w.Code)
		}
	}
	close(stop)
	wg.Wait()
	// A stream opened after the swaps still answers with the current set.
	c := dialMCP(t, mcpServer(t, e.b, testBox).URL, tokA("claude-3"), mcpEntry, nil)
	c.send(t, `{"jsonrpc":"2.0","id":1,"method":"tools/list"}`)
	if l := c.next(t); l != `{"jsonrpc":"2.0","id":1,"result":{"ok":true}}` {
		t.Fatalf("reply %q", l)
	}
	c.pw.Close()
}
