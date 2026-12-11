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
	// A client may stop the server with a signal rather than by closing stdin. The signal ends
	// ctx, which cancels the Zabbix request in flight, so the logout below is not stuck behind
	// it and gets its own full timeout.
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT, syscall.SIGHUP)
	defer stop()
	// Without a handler a write to a closed stdout kills the process with SIGPIPE before the
	// logout; with one the write fails and Serve returns.
	signal.Notify(make(chan os.Signal, 1), syscall.SIGPIPE)
	served := make(chan struct{})
	go func() { z.Serve(ctx, os.Stdin, os.Stdout); close(served) }()
	select {
	case <-served:
	case <-ctx.Done():
	}
	lctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	z.Logout(lctx)
	os.Exit(0)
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
