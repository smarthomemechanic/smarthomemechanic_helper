// The Smart Home Mechanic helper opens a customer's Home Assistant to one
// support session and closes it again. This is the prototype: there is no
// pairing with the website yet, so the tunnel's token comes from the environment.
package main

import (
	"bufio"
	"context"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"runtime"
	"strings"
	"syscall"
	"time"
)

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, "\nError:", err)
		os.Exit(1)
	}
}

func run() (failure error) {
	address := flag.String("ha", "", "address of Home Assistant, found automatically when empty")
	limit := flag.Duration("limit", time.Hour, "how long the session may last")
	listen := flag.String("listen", "127.0.0.1:18123", "local address the tunnel connects to")
	cloudflared := flag.String("cloudflared", "cloudflared", "path of cloudflared")
	local := flag.Bool("no-tunnel", false, "test on this computer only, without a tunnel")
	flag.Parse()

	token := os.Getenv("SHM_TUNNEL_TOKEN")
	os.Unsetenv("SHM_TUNNEL_TOKEN")
	if token == "" && !*local {
		return fmt.Errorf("set SHM_TUNNEL_TOKEN, or use -no-tunnel for a test on this computer")
	}
	if *limit <= 0 || *limit > time.Hour {
		return fmt.Errorf("a session can last an hour at most")
	}
	if *local {
		token = ""
	} else if _, err := exec.LookPath(*cloudflared); err != nil {
		return fmt.Errorf("cloudflared was not found: %w", err)
	}
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM, syscall.SIGHUP)
	defer cancel()
	lines := readLines()

	ha, err := choose(ctx, *address, lines)
	if err != nil {
		return err
	}
	fmt.Println("\nSign in to Home Assistant with an administrator account. The page opens in your browser.")
	fmt.Println("Your password goes only to your own Home Assistant.")
	if err := ha.signIn(ctx, func(link string) {
		fmt.Println("If no page opens, open this address on this computer:\n " + link)
		openBrowser(link)
	}); err != nil {
		return err
	}
	// From here on the helper has access, so every way out has to clean up.
	if left, err := ha.closeAccounts(ctx, ""); err != nil {
		ha.signOut(context.WithoutCancel(ctx))
		return err
	} else if left > 0 {
		fmt.Println("Removed a temporary account left from an earlier session.")
	}
	if err := ha.dropOldSignIns(ctx); err != nil {
		ha.signOut(context.WithoutCancel(ctx))
		return err
	}

	fmt.Printf("\nSmart Home Mechanic wants to connect for up to %s, as an administrator.\n", *limit)
	fmt.Println("They will see everything in Home Assistant, cameras included.")
	if !ask(ctx, lines, "Allow? Type yes: ") {
		fmt.Println("Nothing was opened.")
		return ha.signOut(context.WithoutCancel(ctx))
	}

	s, err := openSession(ctx, ha, *listen, *cloudflared, token)
	if s == nil {
		ha.signOut(context.WithoutCancel(ctx))
		return err
	}
	defer func() {
		fmt.Println("Closing...")
		if err := s.close(2 * time.Minute); err != nil {
			fmt.Printf("\nThe connection is closed, but something was left in Home Assistant.\n"+
				"Open Settings > People > Users and delete %q if it is there.\n", supportName)
			failure = err
			return
		}
		fmt.Println("Closed. The temporary account is deleted and the helper is signed out.")
	}()
	if err != nil {
		return err
	}
	// The website will pass these on. Until then they are shown here.
	fmt.Printf("\nOpen. Temporary account: %s  password: %s\n", s.account.Username, s.account.Password)
	fmt.Println("Press Enter to stop at any time.")
	stop := make(chan struct{})
	go func() {
		if _, ok := <-lines; ok {
			close(stop)
		}
	}()
	reason := s.waitForEnd(ctx, time.Now().Add(*limit), stop, func(left time.Duration) {
		if seconds := int(left.Seconds()); seconds%300 == 0 {
			fmt.Printf("%d minutes left\n", seconds/60)
		}
	})
	fmt.Println("\nThe session ends:", reason+".")
	return nil
}

// choose finds Home Assistant, or takes the address the customer typed.
func choose(ctx context.Context, address string, lines <-chan string) (*homeAssistant, error) {
	if address == "" {
		fmt.Println("Looking for Home Assistant on your network...")
		list := discover(ctx, 3*time.Second)
		if len(list) == 0 {
			list = []found{{Name: "Home Assistant", Address: "homeassistant.local:8123"}}
		}
		for _, item := range list {
			ha, err := newHomeAssistant(item.Address)
			if err != nil || ha.check(ctx) != nil {
				continue
			}
			if ask(ctx, lines, fmt.Sprintf("Found %s %s at %s. Is it yours? Type yes: ", item.Name, item.Version, item.Address)) {
				return ha, nil
			}
		}
		fmt.Print("Type the address you use for Home Assistant at home: ")
		select {
		case address = <-lines:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	ha, err := newHomeAssistant(strings.TrimSpace(address))
	if err != nil {
		return nil, err
	}
	return ha, ha.check(ctx)
}

func readLines() <-chan string {
	lines := make(chan string)
	go func() {
		defer close(lines)
		scanner := bufio.NewScanner(os.Stdin)
		for scanner.Scan() {
			lines <- scanner.Text()
		}
	}()
	return lines
}

func ask(ctx context.Context, lines <-chan string, question string) bool {
	fmt.Print(question)
	select {
	case line := <-lines:
		answer := strings.ToLower(strings.TrimSpace(line))
		return answer == "yes" || answer == "y"
	case <-ctx.Done():
		return false
	}
}

func openBrowser(link string) {
	name, arguments := "xdg-open", []string{link}
	switch runtime.GOOS {
	case "darwin":
		name = "open"
	case "windows":
		name, arguments = "rundll32", []string{"url.dll,FileProtocolHandler", link}
	}
	exec.Command(name, arguments...).Start()
}
