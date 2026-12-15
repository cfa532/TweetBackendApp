package lapp

import (
	"strings"
	"testing"
)

// Before ownerSessionRequired can be switched on, the node log has to name
// every account it would refuse, and stay quiet about verified callers.
func TestUnverifiedCallerIsLogged(t *testing.T) {
	cases := []struct {
		name, authUID, sid, want string
	}{
		{"no session", "uid-a", "", "Tweed toggle_pinned_tweet: Unverified caller: no session, owner=alice bound=true"},
		{"no session, unbound account", "", "", "Tweed toggle_pinned_tweet: Unverified caller: no session, owner=alice bound=false"},
		{"session, unbound account", "", "sid-a", "Tweed toggle_pinned_tweet: Unverified caller: account not bound, owner=alice"},
		{"verified", "uid-a", "sid-a", ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			api := newCommentAPI("nodeA")
			api.addUser("alice", "nodeA", tc.authUID)
			api.sessions["sid-a"] = "uid-a"
			params := map[string]string{}
			if tc.sid != "" {
				params[reqUserSid] = tc.sid
			}
			if err := commentCtx(api, "toggle_pinned_tweet", params).requireOwner("alice"); err != nil {
				t.Fatalf("request refused: %v", err)
			}
			if got := strings.Join(api.warnings, "\n"); got != tc.want {
				t.Fatalf("logged %q, want %q", got, tc.want)
			}
		})
	}
}
