// Command cmd runs the made-up Telegram Bot API of package faketg, to try
// CuliBox's Telegram channel by hand without Telegram:
//
//	go run ./internal/channel/telegram/faketg/cmd
//
// It prints the address for CuliBox, the bot token it takes, the address of its
// control API and the token of that, then runs until it is interrupted. The
// control token is a new one at each start, or FAKETG_CONTROL_TOKEN when that is
// set. For example, with that token in $T:
//
//	curl -s -H "X-Faketg-Token: $T" 127.0.0.1:18081/messages
//	curl -s -H "X-Faketg-Token: $T" 127.0.0.1:18081/say   -d '{"text":"/start CODE"}'
//	curl -s -H "X-Faketg-Token: $T" 127.0.0.1:18081/reply -d '{"msg":4,"text":"go on"}'
//	curl -s -H "X-Faketg-Token: $T" 127.0.0.1:18081/tap   -d '{"msg":4,"data":"..."}'
//
// The person is number 7, "Ann", unless the body has "from" and "name". Both
// addresses must be of this machine only.
package main

import (
	"crypto/rand"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"strings"
	"syscall"

	"github.com/culiops/culibox/internal/channel/telegram/faketg"
)

func main() {
	listen := flag.String("listen", "127.0.0.1:18080", "address of the Bot API")
	control := flag.String("control", "127.0.0.1:18081", "address of the control API")
	token := flag.String("token", "12345:"+strings.Repeat("A", 35), "the made-up bot token it takes")
	flag.Parse()

	s := faketg.New(*token)
	api, err := s.Start(*listen)
	if err != nil {
		fmt.Fprintln(os.Stderr, "faketg:", err)
		os.Exit(1)
	}
	defer s.Close()
	secret := os.Getenv("FAKETG_CONTROL_TOKEN")
	if secret == "" {
		secret = rand.Text()
	}
	ctl, stop, err := s.StartControl(*control, secret)
	if err != nil {
		fmt.Fprintln(os.Stderr, "faketg:", err)
		os.Exit(1)
	}
	defer stop()
	fmt.Printf("bot api  %s\ntoken    %s\ncontrol  %s  %s: %s\n", api, *token, ctl, faketg.ControlHeader, secret)

	end := make(chan os.Signal, 1)
	signal.Notify(end, os.Interrupt, syscall.SIGTERM)
	<-end
}
