package lapp

import (
	"bytes"
	"crypto/sha256"
	"strings"
	"testing"
)

// Every message length up to several blocks, so the padding cases are covered.
func TestSHA256Sum(t *testing.T) {
	for n := 0; n < 400; n++ {
		msg := bytes.Repeat([]byte{byte(n*7 + 1)}, n)
		want := sha256.Sum256(msg)
		if got := sha256Sum(msg); !bytes.Equal(got, want[:]) {
			t.Fatalf("length %d: %x, want %x", n, got, want)
		}
	}
}

// Ids Leither itself issued. Stored passwords were issued the same way, so a
// difference here would lock every password account out.
func TestContentMimeiIDMatchesLeither(t *testing.T) {
	const (
		author  = "5lrADJpzRpYZ82-6jkewoa1w3jB"
		debug   = "d4lRyhABgqOnqY4bURSm_T-4FZ4"
		release = "heWgeGkeBX2gaENbIBS_Iy1mdTS"
		userExt = fileExtPrefix + "user"
	)
	for _, tc := range []struct{ app, ext, mark, want string }{
		{debug, userExt, "filetype", "53Fj73T3IvC2G9bZve9HD4tPXf1"},
		{debug, userExt, "pairtest1", "5jeZPQnrSrdHJaA6IkiTW2C0QW_"},
		{release, userExt, "filetype", "RqxyY3P8IdsRj5XJegiKPTUFhHq"},
		{release, userExt, "pairtest1", "5ZgLb8ims_DY85wnRqZXTkVutfA"},
		{debug, appExt, "12345", "5aTN4TaVZGqmTcFwXzvmb5jFcu3"},
	} {
		if got := contentMimeiID(author, tc.app, tc.ext, tc.mark); got != tc.want {
			t.Errorf("%s: %s, want %s", tc.mark, got, tc.want)
		}
	}
}

// A password stays in the backend, and a stored id that Leither issued still
// matches.
func TestLoginKeepsThePasswordInTheBackend(t *testing.T) {
	api := newCommentAPI("nodeA")
	api.authorSid = "author-sid"
	api.sessions["author-sid"] = "5lrADJpzRpYZ82-6jkewoa1w3jB"
	mid := "mid-" + appExt + "-alice"
	api.addUser(mid, "nodeA", "")
	api.users[mid]["password"] = "5aTN4TaVZGqmTcFwXzvmb5jFcu3"
	api.committed[mid] = true

	c := commentCtx(api, "login", nil)
	c.req[reqAppID] = "d4lRyhABgqOnqY4bURSm_T-4FZ4"
	if _, _, err := c.authenticate("author-sid", "alice", "12345"); err != nil {
		t.Fatalf("correct password refused: %v", err)
	}
	if _, _, err := c.authenticate("author-sid", "alice", "hunter2"); err == nil || err.Error() != "Wrong password" {
		t.Fatalf("wrong password: %v", err)
	}
	calls := strings.Join(api.calls, "\n")
	if !strings.Contains(calls, "create:alice") {
		t.Fatalf("login did not resolve the username: %s", calls)
	}
	if strings.Contains(calls, "12345") || strings.Contains(calls, "hunter2") {
		t.Fatalf("a password left the backend: %s", calls)
	}
}
