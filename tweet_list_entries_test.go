package lapp

import "testing"

// get_tweet_feed answers a slot whose id the client listed in "known" with a
// stub instead of reading the tweet, and keeps one entry per slot so the
// client's "short page means no more" rule still holds.
func TestGetTweetFeedAnswersKnownIdsWithStubs(t *testing.T) {
	api := newCommentAPI("nodeA")
	api.addUser("viewer", "nodeA", "uid-viewer")
	// Oldest first; the feed reads newest first: t3, t2, t1.
	for _, id := range []string{"t1", "t2", "t3"} {
		api.list("viewer", userFollowingsTweets, id)
		api.tweets[id] = map[string]any{"mid": id, "authorId": "viewer", "timestamp": int64(1)}
	}

	ret, err := entryGetTweetFeed(commentCtx(api, "get_tweet_feed", map[string]string{
		"userid":    "viewer",
		"appuserid": "viewer",
		"pn":        "0",
		"ps":        "3",
		"known":     `["t3","t2","unrelated"]`,
	}))
	if err != nil {
		t.Fatalf("get_tweet_feed returned error: %v", err)
	}
	reply, _ := toMap(ret)
	if !mapBool(reply, "success") {
		t.Fatalf("get_tweet_feed failed: %#v", ret)
	}
	tweets, _ := reply["tweets"].([]any)
	if len(tweets) != 3 {
		t.Fatalf("expected one entry per slot, got %d: %#v", len(tweets), tweets)
	}
	for i, id := range []string{"t3", "t2"} {
		stub, _ := toMap(tweets[i])
		if mapStr(stub, "mid") != id || !mapBool(stub, "known") || len(stub) != 2 {
			t.Fatalf("slot %d: expected stub for %s, got %#v", i, id, tweets[i])
		}
	}
	// t1 was not known, so it went through the normal read: whatever that read
	// returns, it must not be a stub.
	if last, ok := toMap(tweets[2]); ok && mapBool(last, "known") {
		t.Fatalf("unknown id answered with a stub: %#v", last)
	}
}

func TestGetTweetFeedRejectsMalformedKnown(t *testing.T) {
	for _, raw := range []string{`"t1"`, `[1]`, `[""]`, `not json`} {
		api := newCommentAPI("nodeA")
		api.addUser("viewer", "nodeA", "uid-viewer")
		ret, err := entryGetTweetFeed(commentCtx(api, "get_tweet_feed", map[string]string{
			"userid":    "viewer",
			"appuserid": "viewer",
			"pn":        "0",
			"ps":        "3",
			"known":     raw,
		}))
		if err != nil {
			t.Fatalf("known=%s: returned error: %v", raw, err)
		}
		if ok, _ := replyMessage(t, ret); ok {
			t.Fatalf("known=%s: accepted, reply %#v", raw, ret)
		}
	}
}
