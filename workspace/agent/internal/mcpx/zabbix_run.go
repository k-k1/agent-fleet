package mcpx

import (
	"context"
	"fmt"
	"net/url"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/secrets"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/zabbixmcp"
)

// runZabbixMCP serves the Zabbix connection connID names (the first when "") on stdio until the
// client closes it, then logs out. It does not exec: the server is this process
// (internal/zabbixmcp), so the password stays in its memory and never reaches an environment.
func runZabbixMCP(connID string) {
	s, err := secrets.Load()
	if err != nil {
		fmt.Fprintf(os.Stderr, "mcp-run zabbix: load secrets: %v\n", err)
		os.Exit(1)
	}
	c, _, err := pickOpsConn("Zabbix", connID, s.ZabbixConns(), zabbixMeta)
	if err == nil && (c.URL == "" || c.User == "" || c.Password == "") {
		err = fmt.Errorf("the Zabbix connection %q has no URL, user or password", c.ID)
	}
	if err != nil {
		fmt.Fprintf(os.Stderr, "mcp-run zabbix: %v\n", err)
		os.Exit(1)
	}
	z := zabbixmcp.New(c.URL, c.User, c.Password, zabbixAbout(c))
	logout := func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		z.Logout(ctx)
	}
	// A client that stops the server with a signal rather than by closing stdin still gets the
	// session closed. Logout waits for a call in flight (it takes the client's lock), so the
	// wait is bounded here rather than by that call's timeout.
	sig := make(chan os.Signal, 1)
	signal.Notify(sig, syscall.SIGTERM, syscall.SIGINT, syscall.SIGHUP)
	go func() {
		<-sig
		done := make(chan struct{})
		go func() { logout(); close(done) }()
		select {
		case <-done:
		case <-time.After(5 * time.Second):
		}
		os.Exit(0)
	}()
	z.Serve(os.Stdin, os.Stdout)
	logout()
}

// zabbixAbout names the connection for the model: its label and the frontend's host, never
// the user or the password.
func zabbixAbout(c secrets.ZabbixConn) string {
	host := c.URL
	if u, err := url.Parse(c.URL); err == nil && u.Host != "" {
		host = u.Host
	}
	if c.Label != "" {
		return c.Label + " (" + host + ")"
	}
	return host
}
