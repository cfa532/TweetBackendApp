package lapp

import (
	"os"
	"strings"
	"testing"
)

// A write needs the session of the Leither user the account is bound to,
// whatever else the account stores.
func TestOwnerWriteNeedsTheAccountsSession(t *testing.T) {
	for _, tc := range []struct{ name, authUID, sid, want string }{
		{"no session", "uid-a", "", errSessionInvalid},
		{"unknown session", "uid-a", "sid-x", errSessionInvalid},
		{"another user's session", "uid-a", "sid-b", "This session does not own account alice"},
		{"own session", "uid-a", "sid-a", ""},
		{"unbound account, no session", "", "", errSessionInvalid},
		{"unbound account", "", "sid-a", "Account alice is not bound to an identity; sign in again"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			api := newCommentAPI("nodeA")
			api.addUser("alice", "nodeA", tc.authUID)
			api.users["alice"]["password"] = "stored-id"
			api.sessions["sid-a"], api.sessions["sid-b"] = "uid-a", "uid-b"
			params := map[string]string{"userid": "alice"}
			if tc.sid != "" {
				params[reqUserSid] = tc.sid
			}
			got := ""
			if err := commentCtx(api, "delete_account", params).requireOwner("alice"); err != nil {
				got = err.Error()
			}
			if got != tc.want {
				t.Fatalf("got %q, want %q", got, tc.want)
			}
		})
	}
}

// The operator's reset replaces the password an account needs to be bound to a
// Leither user. Nothing reads one in a bound account.
func TestPasswordResetAddsNoStoredPassword(t *testing.T) {
	home, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chdir(t.TempDir()); err != nil {
		t.Fatal(err)
	}
	defer os.Chdir(home)
	if err := os.WriteFile(passwordResetFile, []byte(`{"username":"alice","password":"new"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, authUID, stored string
		replaced              bool
	}{
		{"unbound", "", "old-id", true},
		{"bound", "uid-a", "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			api := newCommentAPI("nodeA")
			api.authorSid = "author-sid"
			api.sessions["author-sid"] = "5lrADJpzRpYZ82-6jkewoa1w3jB"
			mid := "mid-" + appExt + "-alice"
			api.addUser(mid, "nodeA", tc.authUID)
			if tc.stored != "" {
				api.users[mid]["password"] = tc.stored
			}
			api.committed[mid] = true

			ret, err := entryResetPassword(commentCtx(api, "reset_password", map[string]string{"username": "alice"}))
			reply, _ := toMap(ret)
			if err != nil || !mapBool(reply, "success") || mapStr(reply, "authUid") != tc.authUID {
				t.Fatalf("reset failed: %#v, err=%v", ret, err)
			}
			if got := mapStr(api.users[mid], "password"); (got != tc.stored) != tc.replaced || hasCall(api, "backup:") != tc.replaced {
				t.Fatalf("stored password %q -> %q, want replaced=%t", tc.stored, got, tc.replaced)
			}
		})
	}
}

// writtenAPI keeps the bytes written to File objects.
type writtenAPI struct {
	*commentAPI
	written []string
}

func (a *writtenAPI) MFSetData(h string, b []byte, offset int64) (int, error) {
	a.written = append(a.written, string(b))
	return len(b), nil
}

// Register needs a session and never stores the password it is sent.
func TestRegisterNeedsASession(t *testing.T) {
	api := newCommentAPI("nodeA")
	api.authorSid = "author-sid"
	api.sessions["author-sid"], api.sessions["sid-a"] = "5lrADJpzRpYZ82-6jkewoa1w3jB", "uid-a"
	params := map[string]string{"user": `{"username":"alice","password":"pw"}`}

	ret, _ := entryRegister(commentCtx(api, "register", params))
	if ok, msg := replyMessage(t, ret); ok || msg != "Update the app to create an account" {
		t.Fatalf("registered without a session: %t / %s", ok, msg)
	}
	if len(api.calls) != 0 {
		t.Fatalf("a refused registration left something behind: %v", api.calls)
	}

	params[reqUserSid] = "sid-a"
	files := &writtenAPI{commentAPI: api}
	c := commentCtx(api, "register", params)
	c.api = files
	ret, _ = entryRegister(c)
	if ok, msg := replyMessage(t, ret); !ok {
		t.Fatalf("registration with a session failed: %s", msg)
	}
	stored := strings.Join(files.written, "\n")
	if !strings.Contains(stored, `"authUid":"uid-a"`) || strings.Contains(stored, "password") {
		t.Fatalf("stored account: %s", stored)
	}
}

// The password stored in an account serves once, to bind the account. After
// that only a session signs in, and the stored password is gone.
func TestStoredPasswordOnlyBindsTheAccount(t *testing.T) {
	api := newCommentAPI("nodeA")
	api.authorSid = "author-sid"
	api.sessions["author-sid"], api.sessions["sid-a"] = "5lrADJpzRpYZ82-6jkewoa1w3jB", "uid-a"
	mid := "mid-" + appExt + "-alice"
	api.addUser(mid, "nodeA", "")
	api.committed[mid] = true
	login := func(sid string) (bool, string) {
		params := map[string]string{"username": "alice", "password": "12345"}
		if sid != "" {
			params[reqUserSid] = sid
		}
		c := commentCtx(api, "login", params)
		c.req[reqAppID] = "d4lRyhABgqOnqY4bURSm_T-4FZ4"
		ret, err := entryLogin(c)
		if err != nil {
			t.Fatal(err)
		}
		return replyMessage(t, ret)
	}
	const storedID = "5aTN4TaVZGqmTcFwXzvmb5jFcu3" // 12345 in the debug app
	api.users[mid]["password"] = storedID

	if ok, msg := login(""); !ok {
		t.Fatalf("an unbound account could not prove its password: %s", msg)
	}
	// Signing in with a session removes it: from an account being bound, and from
	// one that was bound before this rule.
	for _, authUID := range []string{"", "uid-a"} {
		api.users[mid] = map[string]any{"mid": mid, "username": "alice", "hostIds": []string{"nodeA"}, "authUid": authUID, "password": storedID}
		if authUID != "" {
			if ok, msg := login(""); ok || msg != "Wrong password, or this app needs an update" {
				t.Fatalf("a bound account signed in without a session: %t / %s", ok, msg)
			}
		}
		if ok, msg := login("sid-a"); !ok {
			t.Fatalf("authUid %q: sign-in failed: %s", authUID, msg)
		}
		saved, _ := toMap(api.hashValues[mid+"/"+ownerDataKey])
		if mapStr(saved, "authUid") != "uid-a" || has(saved, "password") {
			t.Fatalf("authUid %q: saved account %#v", authUID, saved)
		}
	}
}

// A post names its author; only the author's session or agent key backs the
// claim. A node app code or a signature that does not verify does not.
func TestPostNeedsTheAuthorsSession(t *testing.T) {
	signature := strings.Repeat("A", 86) + "=="
	for name, params := range map[string]map[string]string{
		"no session":    {},
		"node app code": {"nodeappcode": "code-node"},
		"agent":         {"agentAuth": `{"mimeiId":"alice","signature":"` + signature + `","timestamp":` + toString(nowMillis()) + `}`},
	} {
		t.Run(name, func(t *testing.T) {
			api := newCommentAPI("nodeA")
			api.addUser("alice", "nodeA", "uid-a")
			api.users["alice"]["agentPublicKey"] = "key"
			api.codes["code-node"] = map[string]string{"nodeid": "nodeB", "forapp": "aid-test"}
			params["tweet"] = `{"authorId":"alice","content":"hi"}`
			ret, _ := entryAddTweet(commentCtx(api, "add_tweet", params))
			ok, msg := replyMessage(t, ret)
			if ok || (msg != errSessionInvalid && msg != "Agent authentication failed: Invalid signature") {
				t.Fatalf("reply %t / %s", ok, msg)
			}
		})
	}
}
