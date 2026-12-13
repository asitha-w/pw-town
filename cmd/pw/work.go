package main

import (
	"fmt"
	"net/http"
	"net/url"
	"os"
	"strings"

	"github.com/spf13/cobra"

	"github.com/dbos-inc/dbos-transact-golang/dbos"

	"github.com/asitha-w/pw-town/assets"
	"github.com/asitha-w/pw-town/internal/runner"
)

// runnerWork registers the town-app workflows a runner serves beyond watches: plan
// steps and Mayor turns on a runner serving agents queues.
func runnerWork(ctx dbos.Context, env *runner.Env) {
	if !runner.ServesAgents(env.Runner) {
		return
	}
	pw, _ := os.Executable()
	settings, _ := assets.FS.ReadFile("agent-settings.json")
	skills := map[string]string{} // a kind's skill is skills/<kind>/SKILL.md
	for _, k := range []string{"worker", "mayor", "citizen"} {
		if b, err := assets.FS.ReadFile("skills/" + k + "/SKILL.md"); err == nil {
			skills[k] = string(b)
		}
	}
	(&runner.Steps{Env: env, Claude: []string{"claude"}, Pw: pw, Settings: settings, Skills: skills}).Register(ctx)
}

// workVerb is a command on one Work (work-7): act posts to its route and says what happened. Its
// arguments are the words of use after the verb.
func workVerb(use, short, long string, act func(cmd *cobra.Command, x thing, args []string) error) *cobra.Command {
	return &cobra.Command{Use: use, Short: short, Long: long, Args: cobra.ExactArgs(len(strings.Fields(use)) - 1),
		RunE: func(cmd *cobra.Command, args []string) error {
			x, err := resolve(cmd, args[0], "work")
			if err != nil {
				return err
			}
			return act(cmd, x, args)
		}}
}

func newSay() *cobra.Command {
	return workVerb("say <work> <words>", "Say something to a live Work: it reads it before its next round and while it waits, and its Mayor is told", "",
		func(cmd *cobra.Command, x thing, args []string) error {
			return post(cmd, "/v1/work/"+url.PathEscape(x.Ref)+"/say", map[string]string{"text": args[1]}, "said to "+x.ID)
		})
}

func newAgain() *cobra.Command {
	return workVerb("again <work> <what-was-wrong>", "Send a Work back: a finished one starts again on its key, reading what it learned and your words first",
		"A finished Work's key gets a new Work whose Mayor reads the finished one's knowledge node and your words\n"+
			"first. A live Work whose answer waits on you (reply done) works another round with your words instead. A\n"+
			"Work that is still working is refused: tell it with pw say. A mistake in the town's work is never fixed\n"+
			"by hand: say what was wrong, and the town works again.",
		func(cmd *cobra.Command, x thing, args []string) error {
			var out map[string]string
			err := do(cmd, http.MethodPost, "/v1/work/"+url.PathEscape(x.Ref)+"/again", map[string]string{"text": args[1]}, &out)
			if err == nil {
				fmt.Fprintln(cmd.OutOrStdout(), "working again: "+out["work"])
			}
			return err
		})
}

func newEnd() *cobra.Command {
	return workVerb("end <work>", "End one Work for good: its runs are killed, its waits leave the inbox, and it ends stopped (no knowledge is written)",
		"pw end finishes one Work. pw stop is the kill switch for the whole town: it holds every Work until pw start.",
		func(cmd *cobra.Command, x thing, _ []string) error {
			return post(cmd, "/v1/work/"+url.PathEscape(x.Ref)+"/stop", nil, "ended: "+x.ID)
		})
}
