// Command cmd runs the made-up Telegram Bot API of package faketg, to try
// CuliBox's Telegram channel by hand without Telegram:
//
//	go run ./internal/channel/telegram/faketg/cmd
//
// It prints the address for CuliBox, the bot token it takes and the address of
// its control API, then runs until it is interrupted. For example:
//
//	curl -s localhost:18081/messages
//	curl -s localhost:18081/say   -d '{"text":"/start CODE"}'
//	curl -s localhost:18081/reply -d '{"msg":4,"text":"go on"}'
//	curl -s localhost:18081/tap   -d '{"msg":4,"data":"..."}'
//
// The person is number 7, "Ann", unless the body has "from" and "name".
package main

import (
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
	ctl, stop, err := s.StartControl(*control)
	if err != nil {
		fmt.Fprintln(os.Stderr, "faketg:", err)
		os.Exit(1)
	}
	defer stop()
	fmt.Printf("bot api  %s\ntoken    %s\ncontrol  %s\n", api, *token, ctl)

	end := make(chan os.Signal, 1)
	signal.Notify(end, os.Interrupt, syscall.SIGTERM)
	<-end
}
