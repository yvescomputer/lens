package monitor

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/yvescomputer/lens/internal/core"
)

type engineFunc func(context.Context, core.QueryRequest) (*core.QueryResult, error)

type slowEngine struct {
	core.Engine
	query engineFunc
}

func (e slowEngine) Query(ctx context.Context, r core.QueryRequest) (*core.QueryResult, error) {
	return e.query(ctx, r)
}

func (g *rig) add(org string, n int, in Input) {
	g.t.Helper()
	for range n {
		if _, err := g.Create(context.Background(), org, "web", in); err != nil {
			g.t.Fatal(err)
		}
	}
}

func (g *rig) wait(what string, done <-chan struct{}) {
	g.t.Helper()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		g.t.Error(what)
	}
}

// One org with webhooks that never answer, or with queries that run until their limit, must not
// delay the alerts of another org.
func TestOneOrgCannotDelayTheAlertsOfOthers(t *testing.T) {
	for _, slow := range []string{"webhooks", "queries"} {
		t.Run(slow, func(t *testing.T) {
			g := newRig(t)
			told, release := make(chan struct{}, 10), make(chan struct{})
			g.client.Transport = roundTrip(func(r *http.Request) (*http.Response, error) {
				if r.URL.Host == "good.example.com" {
					told <- struct{}{}
				} else {
					<-release
				}
				return nil, errors.New("closed")
			})
			g.add("org_slow", 20, Input{Name: "a", Query: "['web'] | where slow", Notify: Notify{Webhook: "https://slow.example.com/"}})
			g.clock = g.clock.Add(time.Second)
			g.add("org_good", 1, Input{Name: "a", Query: "['web']", Notify: Notify{Webhook: "https://good.example.com/"}})
			g.clock = g.clock.Add(time.Minute)
			g.Service.engine = slowEngine{query: func(_ context.Context, r core.QueryRequest) (*core.QueryResult, error) {
				if slow == "queries" && strings.Contains(r.Query, "slow") {
					<-release
				}
				return &core.QueryResult{Rows: [][]any{{1.0}}}, nil
			}}
			ctx, stop := context.WithCancel(context.Background())
			ended := make(chan struct{})
			go func() { g.Run(ctx); close(ended) }()
			g.wait("the other org was not told", told)
			stop()
			close(release)
			g.wait("Run does not end", ended)
		})
	}
}

func TestShutdownDoesNotWaitLongForWebhooks(t *testing.T) {
	g := newRig(t)
	calls := make(chan struct{}, 10)
	g.client.Transport = roundTrip(func(r *http.Request) (*http.Response, error) {
		calls <- struct{}{}
		<-r.Context().Done()
		return nil, r.Context().Err()
	})
	g.grace = 50 * time.Millisecond
	g.add("org_a", 1, Input{Name: "a", Query: "['web']", Op: ">=", Notify: Notify{Webhook: "https://slow.example.com/"}})
	g.clock = g.clock.Add(time.Minute)
	ctx, stop := context.WithCancel(context.Background())
	ended := make(chan struct{})
	go func() { g.Run(ctx); close(ended) }()
	<-calls
	stop()
	g.wait("still waiting", ended)
}
