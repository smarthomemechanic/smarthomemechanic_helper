package main

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"
)

const (
	supportName       = "Smart Home Mechanic support"
	supportUserPrefix = "shm-support-"
	clientPath        = "/smarthomemechanic-helper"
)

// homeAssistant talks to the customer's Home Assistant with the customer's own
// sign-in. The tokens stay in memory and are revoked when the session ends.
type homeAssistant struct {
	base     *url.URL
	client   *http.Client
	clientID string
	refresh  string
}

type supportAccount struct{ ID, Username, Password string }

type haUser struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	Username string `json:"username"`
}

func newHomeAssistant(address string) (*homeAssistant, error) {
	if !strings.Contains(address, "://") {
		address = "http://" + address
	}
	base, err := url.Parse(strings.TrimRight(address, "/"))
	if err != nil || base.Hostname() == "" || (base.Scheme != "http" && base.Scheme != "https") {
		return nil, fmt.Errorf("%q is not an address of Home Assistant", address)
	}
	return &homeAssistant{base: base, client: &http.Client{Transport: newTransport(), Timeout: 15 * time.Second}}, nil
}

// check tells Home Assistant apart from any other web server.
func (h *homeAssistant) check(ctx context.Context) error {
	request, _ := http.NewRequestWithContext(ctx, http.MethodGet, h.base.String()+"/auth/providers", nil)
	response, err := h.client.Do(request)
	if err != nil {
		return err
	}
	defer response.Body.Close()
	var answer struct {
		Providers []struct{ Type string } `json:"providers"`
	}
	if response.StatusCode != http.StatusOK || json.NewDecoder(response.Body).Decode(&answer) != nil || len(answer.Providers) == 0 {
		return errors.New("something answers there, but it isn't a ready Home Assistant")
	}
	return nil
}

// signIn sends the customer to Home Assistant's own sign-in page. The password
// is typed there, never here.
func (h *homeAssistant) signIn(ctx context.Context, show func(address string)) error {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return err
	}
	h.clientID = "http://" + listener.Addr().String() + clientPath
	redirect := "http://" + listener.Addr().String() + "/signed-in"
	state := rand.Text()
	codes := make(chan string, 1)
	server := &http.Server{ReadHeaderTimeout: 10 * time.Second, Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/signed-in" || r.URL.Query().Get("state") != state || r.URL.Query().Get("code") == "" {
			http.NotFound(w, r)
			return
		}
		fmt.Fprintln(w, "Signed in. You can close this page and go back to the Smart Home Mechanic helper.")
		select {
		case codes <- r.URL.Query().Get("code"):
		default:
		}
	})}
	go server.Serve(listener)
	defer func() {
		stop, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		server.Shutdown(stop)
	}()

	show(h.base.String() + "/auth/authorize?" + url.Values{
		"response_type": {"code"}, "client_id": {h.clientID}, "redirect_uri": {redirect}, "state": {state},
	}.Encode())
	select {
	case code := <-codes:
		token, err := h.token(ctx, url.Values{"grant_type": {"authorization_code"}, "code": {code}})
		h.refresh = token.Refresh
		return err
	case <-ctx.Done():
		return ctx.Err()
	}
}

type haToken struct {
	Access  string `json:"access_token"`
	Refresh string `json:"refresh_token"`
}

func (h *homeAssistant) token(ctx context.Context, form url.Values) (haToken, error) {
	var token haToken
	form.Set("client_id", h.clientID)
	request, _ := http.NewRequestWithContext(ctx, http.MethodPost, h.base.String()+"/auth/token", strings.NewReader(form.Encode()))
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	response, err := h.client.Do(request)
	if err != nil {
		return token, err
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return token, fmt.Errorf("Home Assistant refused the sign-in (%s)", response.Status)
	}
	return token, json.NewDecoder(response.Body).Decode(&token)
}

// signOut takes back the helper's own access.
func (h *homeAssistant) signOut(ctx context.Context) error {
	form := url.Values{"token": {h.refresh}}
	request, _ := http.NewRequestWithContext(ctx, http.MethodPost, h.base.String()+"/auth/revoke", strings.NewReader(form.Encode()))
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	response, err := h.client.Do(request)
	if err != nil {
		return err
	}
	response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return fmt.Errorf("signing out failed (%s)", response.Status)
	}
	return nil
}

// commands signs in to the WebSocket API and runs the commands in run.
func (h *homeAssistant) commands(ctx context.Context, run func(call func(command map[string]any, result any) error) error) error {
	// An access token lasts 30 minutes and a session is longer, so get a new one.
	token, err := h.token(ctx, url.Values{"grant_type": {"refresh_token"}, "refresh_token": {h.refresh}})
	if err != nil {
		return err
	}
	connection, _, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(h.base.String(), "http")+"/api/websocket",
		&websocket.DialOptions{HTTPClient: &http.Client{Transport: h.client.Transport}})
	if err != nil {
		return err
	}
	defer connection.CloseNow()
	connection.SetReadLimit(4 << 20)

	var message struct{ Type string }
	if err := wsjson.Read(ctx, connection, &message); err != nil {
		return err
	}
	if err := wsjson.Write(ctx, connection, map[string]string{"type": "auth", "access_token": token.Access}); err != nil {
		return err
	}
	if err := wsjson.Read(ctx, connection, &message); err != nil {
		return err
	}
	if message.Type != "auth_ok" {
		return errors.New("Home Assistant refused the sign-in")
	}
	id := 0
	return run(func(command map[string]any, result any) error {
		id++
		command["id"] = id
		if err := wsjson.Write(ctx, connection, command); err != nil {
			return err
		}
		var answer struct {
			ID      int
			Success bool
			Result  json.RawMessage
			Error   struct{ Code, Message string }
		}
		for answer.ID != id {
			if err := wsjson.Read(ctx, connection, &answer); err != nil {
				return err
			}
		}
		if !answer.Success {
			if answer.Error.Code == "unauthorized" {
				return errors.New("this needs an administrator account in Home Assistant")
			}
			return fmt.Errorf("%s: %s", command["type"], answer.Error.Message)
		}
		if result == nil {
			return nil
		}
		return json.Unmarshal(answer.Result, result)
	})
}

// openAccount creates the temporary administrator. "Local only" makes Home
// Assistant refuse it from outside the home network, should it ever be left behind.
func (h *homeAssistant) openAccount(ctx context.Context) (supportAccount, error) {
	account := supportAccount{Username: supportUserPrefix + strings.ToLower(rand.Text()[:8]), Password: rand.Text()}
	err := h.commands(ctx, func(call func(map[string]any, any) error) error {
		var created struct{ User haUser }
		if err := call(map[string]any{"type": "config/auth/create", "name": supportName,
			"group_ids": []string{"system-admin"}, "local_only": true}, &created); err != nil {
			return err
		}
		account.ID = created.User.ID
		return call(map[string]any{"type": "config/auth_provider/homeassistant/create",
			"user_id": account.ID, "username": account.Username, "password": account.Password}, nil)
	})
	return account, err
}

// closeAccounts deletes the account with this ID, even if it was renamed during
// the session, and every support account that a crash left behind. It checks that
// none remains and returns how many it deleted. The ID may be empty.
func (h *homeAssistant) closeAccounts(ctx context.Context, id string) (int, error) {
	deleted := 0
	err := h.commands(ctx, func(call func(map[string]any, any) error) error {
		for round := 0; ; round++ {
			var users []haUser
			if err := call(map[string]any{"type": "config/auth/list"}, &users); err != nil {
				return err
			}
			left := 0
			for _, user := range users {
				// An account without a username is one whose creation was interrupted.
				ours := user.Name == supportName && (user.Username == "" || strings.HasPrefix(user.Username, supportUserPrefix))
				if !ours && (id == "" || user.ID != id) {
					continue
				}
				left++
				if round == 0 {
					if err := call(map[string]any{"type": "config/auth/delete", "user_id": user.ID}, nil); err != nil {
						return err
					}
					deleted++
				}
			}
			if left == 0 {
				return nil
			}
			if round > 0 {
				return errors.New("the temporary account is still there")
			}
		}
	})
	return deleted, err
}

// dropOldSignIns removes sign-ins of the helper that a crash left behind. Nobody
// has their tokens any more, but they would stay in the customer's list for months.
func (h *homeAssistant) dropOldSignIns(ctx context.Context) error {
	return h.commands(ctx, func(call func(map[string]any, any) error) error {
		var signIns []struct {
			ID       string `json:"id"`
			ClientID string `json:"client_id"`
			Current  bool   `json:"is_current"`
		}
		if err := call(map[string]any{"type": "auth/refresh_tokens"}, &signIns); err != nil {
			return err
		}
		for _, signIn := range signIns {
			if signIn.Current || !strings.HasPrefix(signIn.ClientID, "http://127.0.0.1:") || !strings.HasSuffix(signIn.ClientID, clientPath) {
				continue
			}
			if err := call(map[string]any{"type": "auth/delete_refresh_token", "refresh_token_id": signIn.ID}, nil); err != nil {
				return err
			}
		}
		return nil
	})
}
