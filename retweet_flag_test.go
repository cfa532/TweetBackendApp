package lapp

import (
	"strings"
	"testing"

	"Leither/lapi"
)

// Hgetall lists what Hset stored under one object's hash.
func (a *commentAPI) Hgetall(mmsid, key string) ([]lapi.FVPair, error) {
	prefix := strings.TrimPrefix(mmsid, "open:") + "/" + key + "/"
	out := []lapi.FVPair{}
	for id := range a.hashFields {
		if field, ok := strings.CutPrefix(id, prefix); ok {
			out = append(out, lapi.FVPair{Field: field, Value: a.hashValues[id]})
		}
	}
	return out, nil
}

// A user may retweet a tweet more than once, so the retweet list is keyed by
// retweet id with the retweeting user as the value. The viewer's "retweeted"
// flag has to be found among the values.
func TestRetweetedByFindsTheViewerAmongRecordValues(t *testing.T) {
	api := newCommentAPI("nodeA")
	c := commentCtx(api, "get_tweet", nil)
	records := map[string]string{"rt-1": "viewer", "rt-2": "viewer", "rt-3": "other"}
	for retweetID, userID := range records {
		if err := c.hset("tweet", tweetRetweetList, retweetID, userID); err != nil {
			t.Fatal(err)
		}
	}

	if got, err := c.retweetedBy("tweet", "viewer"); err != nil || !got {
		t.Fatalf("viewer holds two retweets, got retweeted=%t err=%v", got, err)
	}
	if got, err := c.retweetedBy("tweet", "nobody"); err != nil || got {
		t.Fatalf("a user without a retweet was reported as retweeted, err=%v", err)
	}
	// The old field lookup by user id cannot see any of these records.
	if found, _ := c.hhas("tweet", tweetRetweetList, "viewer"); found {
		t.Fatal("the list is expected to be keyed by retweet id")
	}
}

// apply_retweet reads its reply before writing, and clients adopt that reply,
// so it must report the user's flag as the list stands after the write.
func TestApplyRetweetReplyReportsTheUsersFlagAfterTheWrite(t *testing.T) {
	api := newCommentAPI("nodeB")
	api.addUser("pauthor", "nodeB", "uid-pauthor")
	api.addUser("liker", "nodeA", "uid-liker")
	api.authorSid, api.authorUID = "author-session", "uid-author"
	api.sessions["author-session"] = "uid-author"
	api.tweets["parent"] = map[string]any{"mid": "parent", "authorId": "pauthor"}
	api.codes["code-node"] = map[string]string{"nodeid": "nodeA", "forapp": "aid-test"}

	apply := func(retweetID, wanted string) any {
		t.Helper()
		ret, err := entryApplyRetweet(commentCtx(api, "apply_retweet", map[string]string{
			"tweetid": "parent", "authorid": "pauthor", "userid": "liker",
			"retweetid": retweetID, "wanted": wanted, "nodeappcode": "code-node",
		}))
		reply, ok := toMap(ret)
		if err != nil || !ok || !mapBool(reply, "success") {
			t.Fatalf("apply %s wanted=%s failed: %#v, err=%v", retweetID, wanted, ret, err)
		}
		tweet, _ := toMap(reply["tweet"])
		flags, _ := tweet["favorites"].([]any)
		if len(flags) != 3 {
			t.Fatalf("reply carries no viewer flags: %#v", tweet)
		}
		return flags[2]
	}

	steps := []struct {
		retweetID, wanted string
		retweeted         bool
	}{
		{"rt-1", "true", true},
		{"rt-2", "true", true},
		{"rt-1", "false", true}, // still holds rt-2
		{"rt-2", "false", false},
	}
	for _, step := range steps {
		if retweeted := apply(step.retweetID, step.wanted); retweeted != step.retweeted {
			t.Fatalf("after %s wanted=%s: retweeted=%v, want %t",
				step.retweetID, step.wanted, retweeted, step.retweeted)
		}
	}
}
