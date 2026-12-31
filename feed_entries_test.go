package lapp

import (
	"slices"
	"testing"
)

// feedAPI adds the provider check, which Leither offers as an optional
// capability, to the shared fixture.
type feedAPI struct{ *commentAPI }

func (a feedAPI) MiMeiIsProvider(sid, mid string) (bool, error) { return true, nil }

// Followed users' tweets reach the feed even when the account itself, or another
// followed user, already has a newer entry there. Member names are their own
// scores in this fixture.
func TestUpdateFollowingTweetsUsesACutoffPerFollowedUser(t *testing.T) {
	api := newCommentAPI("nodeA")
	api.authorSid = "author-sid"
	for _, uid := range []string{"viewer", "quiet", "busy"} {
		api.addUser(uid, "nodeA", "uid-"+uid)
	}
	for _, uid := range []string{"quiet", "busy"} {
		api.hashFields["viewer/"+userFollowingsList+"/"+uid] = true
	}
	// 90 is the viewer's own post, newer than everything the others wrote.
	for _, id := range []string{"10", "20", "90"} {
		api.list("viewer", userFollowingsTweets, id)
	}
	// 5 predates the follow and was never seeded, so it stays out.
	for _, id := range []string{"5", "10", "30", "40"} {
		api.list("quiet", userTweetList, id)
	}
	for _, id := range []string{"20", "50"} {
		api.list("busy", userTweetList, id)
	}

	refresh := func() {
		t.Helper()
		c := commentCtx(api, "update_following_tweets", map[string]string{
			"appuserid": "viewer", "hostid": "nodeA",
		})
		c.api = feedAPI{api}
		ret, err := entryUpdateFollowingTweets(c)
		if err != nil {
			t.Fatalf("update_following_tweets returned error: %v", err)
		}
		if ok, message := replyMessage(t, ret); !ok {
			t.Fatalf("update_following_tweets failed: %s", message)
		}
	}
	assertFeed := func(want ...string) {
		t.Helper()
		got := slices.Clone(api.members["viewer/"+userFollowingsTweets])
		slices.Sort(got)
		if !slices.Equal(got, want) {
			t.Fatalf("feed = %v, want %v", got, want)
		}
	}

	refresh()
	assertFeed("10", "20", "30", "40", "50", "90")

	// A second refresh finds nothing new and adds nothing twice.
	refresh()
	assertFeed("10", "20", "30", "40", "50", "90")
}
