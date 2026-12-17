package lapp

import (
	"slices"
	"testing"
)

// privateTweetAPI holds one public and one private tweet by alice, and bob, who
// follows along with a session of his own. closed says whether the private one
// is also closed to guests in Leither, as every one written from now on is.
func privateTweetAPI(closed bool) *commentAPI {
	api := newCommentAPI("nodeA")
	api.addUser("alice", "nodeA", "uid-alice")
	api.addUser("bob", "nodeA", "uid-bob")
	api.authorSid, api.authorUID = "author-session", "uid-author"
	api.sessions["sid-alice"] = "uid-alice"
	api.sessions["sid-bob"] = "uid-bob"
	api.tweets["open"] = map[string]any{"mid": "open", "authorId": "alice", "content": "for all"}
	api.tweets["secret"] = map[string]any{"mid": "secret", "authorId": "alice", "content": "for me", "isPrivate": true}
	api.tweets["reply"] = map[string]any{"mid": "reply", "authorId": "alice", "content": "note"}
	for _, id := range []string{"open", "secret"} {
		api.list("alice", userTweetList, id)
	}
	api.list("secret", tweetCommentList, "reply")
	if closed {
		api.rights["secret"] = rightPrivate
	}
	return api
}

// A private tweet is given to its author's session only. The viewer id in the
// request, which anyone can write, does not count.
func TestPrivateTweetIsReadOnlyByItsAuthor(t *testing.T) {
	for _, closed := range []bool{true, false} {
		for _, tc := range []struct {
			sid  string
			want bool
		}{{"sid-alice", true}, {"sid-bob", false}, {"", false}} {
			for _, entry := range []string{"get_tweet", "refresh_tweet", "get_comments", "get_tweets_by_user"} {
				api := privateTweetAPI(closed)
				ret, err := commentCtx(api, "test", nil).callEntry(entry, map[string]string{
					reqVersion: versionV2, "tweetid": "secret", "userid": "alice", "appuserid": "alice",
					"hostid": "nodeA", "pn": "0", "ps": "10", reqUserSid: tc.sid,
				})
				if err != nil {
					t.Fatalf("%s: %v", entry, err)
				}
				reply, _ := toMap(ret)
				got := mapBool(reply, "success")
				if entry == "get_tweets_by_user" {
					tweets, _ := reply["tweets"].([]any)
					if !got || len(tweets) != 2 || tweets[1] == nil {
						t.Fatalf("closed=%t session %q: the page lost a slot or the public tweet: %#v", closed, tc.sid, ret)
					}
					got = tweets[0] != nil
				}
				if got != tc.want {
					t.Errorf("closed=%t session %q %s: private tweet given=%t, want %t: %#v", closed, tc.sid, entry, got, tc.want, ret)
				}
				// Clients take "not found" as a deletion.
				if mapStr(reply, "message") == "Tweet not found" {
					t.Errorf("closed=%t session %q %s reports the private tweet as missing", closed, tc.sid, entry)
				}
			}
		}
	}
}

// An expired session is reported, so the app signs in again instead of showing
// its user a list without their private tweets.
func TestReadsReportAnUnknownSession(t *testing.T) {
	for _, entry := range []string{"get_tweet", "refresh_tweet", "get_comments", "get_tweets_by_user", "get_pinned_tweets", "get_user_meta"} {
		ret, err := commentCtx(privateTweetAPI(true), "test", nil).callEntry(entry, map[string]string{
			reqVersion: versionV2, "tweetid": "open", "userid": "alice", "appuserid": "alice",
			"hostid": "nodeA", "type": userBookmarkList, "pn": "0", "ps": "10", reqUserSid: "expired",
		})
		if err != nil {
			t.Fatalf("%s: %v", entry, err)
		}
		if ok, msg := replyMessage(t, ret); ok || msg != errSessionInvalid {
			t.Errorf("%s with an expired session: success=%t message=%q", entry, ok, msg)
		}
	}
}

// Every write of a tweet leaves its Leither right matching its privacy, set
// before the new content is committed.
func TestTweetRightFollowsPrivacy(t *testing.T) {
	newID := "mid-" + fileExtPrefix + "tweet-tweet:alice:req"
	for _, tc := range []struct {
		name, entry, mid string
		params           map[string]string
		want             uint64
	}{
		{"create private", "add_tweet", newID, map[string]string{"requestid": "req", "tweet": `{"authorId":"alice","content":"x","isPrivate":true}`}, rightPrivate},
		{"edit to private", "update_tweet", "open", map[string]string{"isPrivate": "true"}, rightPrivate},
		{"edit to public", "update_tweet", "secret", map[string]string{"isPrivate": "false"}, rightUserObject},
		{"edit text only", "update_tweet", "secret", nil, rightPrivate},
		{"toggle to private", "toggle_tweet_privacy", "open", nil, rightPrivate},
		{"toggle to public", "toggle_tweet_privacy", "secret", nil, rightUserObject},
	} {
		api := privateTweetAPI(false)
		params := map[string]string{reqVersion: versionV2, "tweetid": tc.mid, "appuserid": "alice", "content": "x", reqUserSid: "sid-alice"}
		for k, v := range tc.params {
			params[k] = v
		}
		ret, err := commentCtx(api, "test", nil).callEntry(tc.entry, params)
		if err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		if ok, msg := replyMessage(t, ret); !ok {
			t.Fatalf("%s failed: %s", tc.name, msg)
		}
		if got := api.rights[tc.mid]; got != tc.want {
			t.Errorf("%s: right %#x, want %#x", tc.name, got, tc.want)
		}
		right := slices.Index(api.calls, "right:"+tc.mid)
		commit := slices.IndexFunc(api.calls, func(call string) bool {
			return call == "commit:"+tc.mid || call == "backup:"+tc.mid
		})
		if right < 0 || commit < right {
			t.Errorf("%s: right set at %d, committed at %d", tc.name, right, commit)
		}
	}
}

// An upload never touches an account. Only set_user_avatar, which checks the
// session, makes the account reference the image.
func TestOnlyTheOwnerAttachesAFile(t *testing.T) {
	api := privateTweetAPI(true)
	ret, err := entryUploadIpfs(commentCtx(api, "upload_ipfs", map[string]string{
		"fsid": "temp", "finished": "true", "referenceid": "alice",
	}))
	if err != nil {
		t.Fatal(err)
	}
	if ok, msg := replyMessage(t, ret); !ok {
		t.Fatalf("upload failed: %s", msg)
	}
	if hasCall(api, "addref:") {
		t.Fatalf("an upload without a session changed an account: %v", api.calls)
	}
	for _, tc := range []struct {
		sid  string
		want bool
	}{{"", false}, {"sid-bob", false}, {"sid-alice", true}} {
		api.calls = nil
		ret, err := entrySetUserAvatar(commentCtx(api, "set_user_avatar", map[string]string{
			"userid": "alice", "avatar": "image", reqUserSid: tc.sid,
		}))
		if err != nil {
			t.Fatal(err)
		}
		ok, msg := replyMessage(t, ret)
		if ok != tc.want || hasCall(api, "addref:alice:image") != tc.want {
			t.Errorf("session %q: avatar set=%t (%s), calls %v", tc.sid, ok, msg, api.calls)
		}
	}
}

// The backend's own work on a tweet, such as deleting a comment or checking its
// author, still reads one that is closed to guests.
func TestBackendReadsAClosedTweetForItself(t *testing.T) {
	tweet, err := commentCtx(privateTweetAPI(true), "test", nil).loadTweet("secret")
	if err != nil || tweet.authorID() != "alice" {
		t.Fatalf("loadTweet: %v, %v", tweet, err)
	}

	// A repeated add_comment, a like on a comment and delete_comment all ask
	// first whether the private parent lists the comment.
	listed, err := commentCtx(privateTweetAPI(true), "test", nil).listedInCommitted("secret", tweetCommentList, "reply")
	if err != nil || !listed {
		t.Fatalf("listedInCommitted: %t, %v", listed, err)
	}

	api := privateTweetAPI(true)
	ret, err := commentCtx(api, "test", nil).callEntry("delete_comment", map[string]string{
		reqVersion: versionV2, "tweetid": "secret", "commentid": "reply", "appuserid": "alice", reqUserSid: "sid-alice",
	})
	if err != nil {
		t.Fatal(err)
	}
	if ok, msg := replyMessage(t, ret); !ok {
		t.Fatalf("delete_comment on a private tweet: %s", msg)
	}
}
