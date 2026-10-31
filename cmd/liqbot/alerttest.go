package main

// `liqbot alert-test`: send ONE test message to the alert webhook (Discord / Slack) and say if it arrived.
// The URL comes from an env variable and is never printed (whoever has it can post to your channel).

import (
	"flag"
	"fmt"
	"net/url"
	"os"
	"time"

	"github.com/dumidu/mev-sim/internal/monitor"
)

func cmdAlertTest(args []string) int {
	fs := flag.NewFlagSet("alert-test", flag.ExitOnError)
	env := fs.String("alert-webhook-env", "ALERT_WEBHOOK", "env variable with the webhook URL (same as detect)")
	_ = fs.Parse(args)
	hook := os.Getenv(*env)
	if hook == "" {
		fmt.Fprintf(os.Stderr, "alert-test: env %s is not set (export %s=<your Discord webhook URL>)\n", *env, *env)
		return 2
	}
	host := "?"
	if u, err := url.Parse(hook); err == nil {
		host = u.Host
	}
	n := &monitor.Notifier{Webhook: hook}
	msg := fmt.Sprintf("liqbot ALERT  TEST  alerts work ✅ (%s). Real ones: NO_BLOCK · RPC_ERRORS · M1_KILLED · LOW_GAS", time.Now().UTC().Format("2006-01-02 15:04 UTC"))
	if err := n.Test(msg); err != nil {
		fmt.Fprintf(os.Stderr, "alert-test: ❌ %v (host %s)\n", err, host)
		return 1
	}
	fmt.Printf("alert-test: ✅ sent to %s - check your channel\n", host)
	return 0
}
