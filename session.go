package main

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/exec"
	"time"
)

// session is one opening of the door. Whatever ends it, close runs.
type session struct {
	ha      *homeAssistant
	account supportAccount
	server  *http.Server
	tunnel  *exec.Cmd
	ended   chan error // The tunnel stopped by itself.
}

// openSession creates the account, then the local proxy, then the tunnel, so
// nothing can come in before the rest is ready.
func openSession(ctx context.Context, ha *homeAssistant, listen, cloudflared, token string) (*session, error) {
	s := &session{ha: ha, ended: make(chan error, 1)}
	listener, err := net.Listen("tcp", listen)
	if err != nil {
		return nil, err
	}
	s.server = &http.Server{Handler: newProxy(ha.base, ha.client.Transport), ReadHeaderTimeout: 10 * time.Second}
	if s.account, err = ha.openAccount(ctx); err != nil {
		listener.Close()
		return s, err
	}
	go s.server.Serve(listener)

	if token == "" { // Local test without a tunnel.
		return s, nil
	}
	s.tunnel = exec.Command(cloudflared, "tunnel", "--no-autoupdate", "run")
	// In the environment, because other programs can read the command line.
	s.tunnel.Env = append(os.Environ(), "TUNNEL_TOKEN="+token)
	detach(s.tunnel)
	if err := s.tunnel.Start(); err != nil {
		s.tunnel = nil
		return s, fmt.Errorf("the tunnel did not start: %w", err)
	}
	go func() { s.ended <- s.tunnel.Wait() }()
	return s, nil
}

// close shuts the door first and cleans up after that. Home Assistant may be
// restarting at that moment, so the clean-up is tried for up to patience.
func (s *session) close(patience time.Duration) error {
	if s.tunnel != nil {
		s.tunnel.Process.Kill()
	}
	if s.server != nil {
		s.server.Close()
		// Close leaves WebSockets alone, and Home Assistant's page is one.
		// Deleting the account below ends them, and so does the end of this program.
	}
	return cleanUp(s.ha, s.account.ID, patience)
}

func cleanUp(ha *homeAssistant, id string, patience time.Duration) error {
	ctx, cancel := context.WithTimeout(context.Background(), patience)
	defer cancel()
	var err error
	for {
		if _, err = ha.closeAccounts(ctx, id); err == nil {
			return ha.signOut(ctx)
		}
		select {
		case <-ctx.Done():
			return errors.Join(errors.New("the temporary account could not be deleted"), err)
		case <-time.After(3 * time.Second):
		}
	}
}

// waitForEnd returns why the session ends. It compares clock times, because a
// plain timer stands still while the computer sleeps.
func (s *session) waitForEnd(ctx context.Context, end time.Time, stop <-chan struct{}, tick func(left time.Duration)) string {
	end = end.Round(0)
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return "the helper was closed"
		case <-stop:
			return "you stopped it"
		case <-s.ended:
			return "the tunnel stopped"
		case <-ticker.C:
			left := end.Sub(time.Now().Round(0))
			if left <= 0 {
				return "the time is up"
			}
			tick(left)
		}
	}
}
