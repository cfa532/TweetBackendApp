// tweet_list_entries.go — tweet edits, timelines and pinning.
//
// # The pagination contract
//
// Timeline entries return exactly one slot per sorted-set entry they scanned,
// with null in the slot when the tweet is missing or hidden. Clients decide
// whether more pages exist by comparing the returned length against the
// requested page size, and compute each page's offset as pageNumber * pageSize
// with no knowledge of what earlier requests did.
//
// That only holds if the response describes precisely the range that was asked
// for. An earlier implementation instead kept scanning until it had a full page
// of usable tweets, dropping the rest. Combined with the former read-time stale-entry cleanup,
// which permanently shifted every later item's rank down, a client's
// offset could drift past live content and report the end of a timeline while
// tweets remained. One bounded read plus null placeholders removes the
// dependency on rank stability between requests.
package lapp

import (
	"fmt"
	"strings"

	"Leither/lapi"
)

// ---------------------------------------------------------------------------
// update_tweet
// ---------------------------------------------------------------------------

// entryUpdateTweet is the author's direct edit on their root node.
func entryUpdateTweet(c *ctx) (any, error) {
	authorID := c.str("appuserid")
	if err := c.requireDirectTweetOwner(authorID); err != nil {
		return respErr(err), nil
	}
	return c.updateTweet(authorID, c.str("tweetid"))
}

// updateTweet is shared by the authorized owner and admin paths.
func (c *ctx) updateTweet(authorID, tweetID string) (any, error) {
	authSid, err := c.authSid()
	if err != nil {
		return respErr(err), nil
	}
	tweetSid, err := c.openMimei(authSid, tweetID, verCur)
	if err != nil {
		return respErr(fmt.Errorf("MMOpen(%s, cur): %v", tweetID, err)), nil
	}
	defer c.closeMimei(tweetSid)

	stored, err := c.getObject(tweetSid, tweetContentKey)
	if err != nil {
		return respErr(err), nil
	}
	if stored == nil {
		return respErr(fmt.Errorf("Tweet not found")), nil
	}
	tweet := tweetObj(stored)
	if tweet.authorID() != authorID {
		return respFail("Tweet does not belong to the named author"), nil
	}
	previousQuote := tweetObj{
		"originalTweetId": tweet.originalTweetID(), "originalAuthorId": tweet.originalAuthorID(),
	}
	embedChanged := false
	if c.present("originalTweetId") || c.present("originalAuthorId") {
		if !c.present("originalTweetId") || !c.present("originalAuthorId") {
			return respFail("Supply both originalTweetId and originalAuthorId, or empty strings to remove the embed"), nil
		}
		originalID, originalAuthorID := c.str("originalTweetId"), c.str("originalAuthorId")
		if (originalID == "") != (originalAuthorID == "") || originalID == tweetID {
			return respFail("Expected an embedded tweet and its author; a tweet cannot embed itself"), nil
		}
		embedChanged = originalID != tweet.originalTweetID() || originalAuthorID != tweet.originalAuthorID()
		if embedChanged {
			// Comment forwarding keeps a source snapshot and its parent together.
			// Changing that parent would misattribute the copied comment body.
			if tweet.quotedCommentID() != "" || tweet.commentRetweetSource() != nil {
				return respFail("Cannot change the source embed of a forwarded comment"), nil
			}
			listed, err := c.listedInCommitted(authorID, userTweetList, tweetID)
			if err != nil {
				return respErr(err), nil
			}
			if !listed {
				return respFail("Only top-level tweets can change their embedded tweet"), nil
			}
			if originalID == "" {
				delete(tweet, "originalTweetId")
				delete(tweet, "originalAuthorId")
				// A standalone legacy quote also records its comment's parent.
				// It remains a top-level tweet when its quote is removed.
				delete(tweet, "parentTweetId")
			} else {
				tweet["originalTweetId"] = originalID
				tweet["originalAuthorId"] = originalAuthorID
			}
		}
	}

	// Attachments are reconciled only when supplied, so a client that only
	// edits text does not clear the media.
	if c.present("attachments") {
		next, err := parseAttachments(c.str("attachments"))
		if err != nil {
			return respErr(err), nil
		}
		if err := c.reconcileAttachments(authSid, tweetID, tweet, next); err != nil {
			return respErr(err), nil
		}
		tweet["attachments"] = next
	}
	if c.present("downloadable") {
		value, err := parseBooleanOption("downloadable", c.str("downloadable"))
		if err != nil {
			return respErr(err), nil
		}
		tweet["downloadable"] = value
	}
	if c.present("isPrivate") {
		value, err := parseBooleanOption("isPrivate", c.str("isPrivate"))
		if err != nil {
			return respErr(err), nil
		}
		tweet["isPrivate"] = value
	}
	// The title is replaced only when supplied, so clients that do not edit
	// titles leave the stored one in place.
	if c.present("title") {
		tweet["title"] = c.str("title")
	}
	tweet["content"] = c.str("content")

	if embedChanged {
		// Match creation's author-to-original reference. Do not drop a shared
		// original while another authored tweet still uses that reference.
		if originalID := tweet.originalTweetID(); originalID != "" {
			if err := c.addRef(authSid, authorID, originalID); err != nil {
				return respErr(err), nil
			}
		}
		if previousID := previousQuote.originalTweetID(); previousID != "" && previousID != tweet.originalTweetID() {
			used, err := c.authorReferencesOriginal(authorID, previousID, tweetID)
			if err != nil {
				return respErr(err), nil
			}
			if !used {
				if err := c.delRef(authSid, authorID, previousID); err != nil {
					return respErr(err), nil
				}
			}
		}
		if err := c.backupDelRef(authSid, authorID, ""); err != nil {
			return respErr(err), nil
		}
	}
	if err := c.setTweetRight(authSid, tweetID, tweet.isPrivate()); err != nil {
		return respErr(err), nil
	}
	if err := c.setValue(tweetSid, tweetContentKey, map[string]any(tweet)); err != nil {
		return respErr(err), nil
	}
	if err := c.backupDelRef(authSid, tweetID, ""); err != nil {
		return respErr(err), nil
	}
	if embedChanged {
		c.afterCommit(func(work *ctx) {
			work.publishCommitted(authSid, authorID)
			if previousQuote.originalTweetID() != "" {
				work.deliverQuoteRetweetState(authSid, authorID, tweetID, previousQuote, "")
			}
			if tweet.originalTweetID() != "" {
				work.deliverQuoteRetweetState(authSid, authorID, tweetID, tweet, "")
				work.ensureProvided(authSid, tweet.originalTweetID())
			}
		})
	}
	if err := c.mimeiPublish(authSid, tweetID); err != nil {
		c.warnf("publish %s failed: %v", tweetID, err)
	}
	c.debugf("local tweet=%s", jsonStringify(map[string]any(tweet)))
	return c.wrapPassthrough(map[string]any{"success": true, "mid": tweetID}), nil
}

// Author references are shared by their authored tweets and quoted originals.
// Only an explicit edit removing an embed needs to check its other owners.
func (c *ctx) authorReferencesOriginal(authorID, originalID, editedTweetID string) (bool, error) {
	used := false
	err := c.readMimei("", authorID, func(userSid string) error {
		all, err := c.zrevrange(userSid, userTweetList, 0, -1)
		if err != nil {
			return err
		}
		for _, pair := range all {
			if pair.Member == editedTweetID {
				continue
			}
			if pair.Member == originalID {
				used = true
				return nil
			}
			tweet, err := c.loadTweet(pair.Member)
			if err != nil {
				return err
			}
			if tweet == nil {
				return fmt.Errorf("Cannot read authored tweet %s while updating references", pair.Member)
			}
			if tweet.originalTweetID() == originalID || tweet.commentRetweetSource().originalTweetID() == originalID {
				used = true
				return nil
			}
		}
		return nil
	})
	return used, err
}

// parseBooleanOption reads a flag that must be stated explicitly. Request
// parameters are strings, so an unrecognised value is rejected rather than
// being read as false.
func parseBooleanOption(name, value string) (bool, error) {
	switch value {
	case "true":
		return true, nil
	case "false":
		return false, nil
	}
	return false, fmt.Errorf("%s must be true or false", name)
}

// parseAttachments decodes a replacement attachment list. Every entry must name
// a Mimei, since that id is what the tweet's reference points at.
func parseAttachments(raw string) ([]any, error) {
	items, err := jsonParseArray(raw)
	if err != nil {
		return nil, fmt.Errorf("Attachments must be an array")
	}
	for _, item := range items {
		attachment, ok := toMap(item)
		if !ok || mapStr(attachment, "mid") == "" {
			return nil, fmt.Errorf("Each attachment must have a valid mid")
		}
		if ts, ok := toFloat(attachment["timestamp"]); ok {
			attachment["timestamp"] = ts
		}
	}
	return items, nil
}

// reconcileAttachments moves the tweet's references from the old attachment set
// to the new one, so removed media stops being referenced and becomes
// collectable while added media is kept alive.
func (c *ctx) reconcileAttachments(authSid, tweetID string, tweet tweetObj, next []any) error {
	previous := map[string]bool{}
	for _, attachment := range tweet.attachments() {
		for _, mid := range mediaMids(attachment) {
			previous[mid] = true
		}
	}
	wanted := map[string]bool{}
	for _, item := range next {
		if attachment, ok := toMap(item); ok {
			for _, mid := range mediaMids(attachment) {
				wanted[mid] = true
			}
		}
	}
	for mid := range previous {
		if !wanted[mid] {
			if err := c.delRef(authSid, tweetID, mid); err != nil {
				return err
			}
		}
	}
	for mid := range wanted {
		if !previous[mid] {
			if err := c.addRef(authSid, tweetID, mid); err != nil {
				return err
			}
		}
	}
	return nil
}

// ---------------------------------------------------------------------------
// toggle_tweet_privacy
// ---------------------------------------------------------------------------

// entryToggleTweetPrivacy flips a tweet between public and private. Only the
// author may do so.
func entryToggleTweetPrivacy(c *ctx) (any, error) {
	appUserID := c.str("appuserid")
	tweetID := c.str("tweetid")

	if err := c.requireDirectTweetOwner(appUserID); err != nil {
		return c.wrapErr(err), nil
	}

	authSid, err := c.authSid()
	if err != nil {
		return c.wrapErr(err), nil
	}
	tweetSid, err := c.openMimei(authSid, tweetID, verCur)
	if err != nil {
		return c.wrapErr(err), nil
	}
	defer c.closeMimei(tweetSid)

	stored, err := c.getObject(tweetSid, tweetContentKey)
	if err != nil {
		return c.wrapErr(err), nil
	}
	if stored == nil {
		return c.wrapErr(fmt.Errorf("Tweet not found")), nil
	}
	tweet := tweetObj(stored)
	if tweet.authorID() != appUserID {
		return c.wrapErr(fmt.Errorf("Only the tweet author can update privacy settings")), nil
	}

	isPrivate := !tweet.isPrivate()
	tweet["isPrivate"] = isPrivate

	if err := c.setTweetRight(authSid, tweetID, isPrivate); err != nil {
		return c.wrapErr(err), nil
	}
	if err := c.setValue(tweetSid, tweetContentKey, map[string]any(tweet)); err != nil {
		return c.wrapErr(err), nil
	}
	if err := c.backupDelRef(authSid, tweetID, ""); err != nil {
		return c.wrapErr(err), nil
	}
	if err := c.mimeiPublish(authSid, tweetID); err != nil {
		c.warnf("publish %s failed: %v", tweetID, err)
	}
	c.debugf("local tweet=%s", jsonStringify(map[string]any(tweet)))
	return c.wrapPrivacy(isPrivate), nil
}

// wrapPrivacy reports the new privacy flag, naming it for v2 callers.
func (c *ctx) wrapPrivacy(result any) any {
	if c.isV2() {
		if b, ok := result.(bool); ok {
			return respOK(map[string]any{"isPrivate": b})
		}
		return respOK(result)
	}
	return result
}

// ---------------------------------------------------------------------------
// get_tweet_id_list
// ---------------------------------------------------------------------------

// entryGetTweetIDList returns a user's public tweet ids, newest first, with
// their scores. Private tweets are excluded: this list is used to publish a
// user's history to others.
func entryGetTweetIDList(c *ctx) (any, error) {
	userID := c.str("userid")

	var public []lapi.ScorePair
	err := c.readMimei("", userID, func(mmsid string) error {
		all, err := c.zrevrange(mmsid, userTweetList, 0, -1)
		if err != nil {
			return err
		}
		c.debugf("user=%s count=%d", userID, len(all))
		for _, pair := range all {
			if pair.Member == "" {
				continue
			}
			tweet, err := c.loadTweet(pair.Member)
			if err != nil {
				c.errorf("stage=open tweet, tweetid=%s, message=%v, request=%s",
					pair.Member, err, c.requestJSON())
				continue
			}
			if tweet != nil && !tweet.isPrivate() {
				public = append(public, pair)
			}
		}
		return nil
	})
	if err != nil {
		return c.wrapErrList(err), nil
	}
	c.debugf("user=%s publicTweetCount=%d", userID, len(public))
	return c.wrap(scorePairValues(public)), nil
}

// ---------------------------------------------------------------------------
// get_tweets_by_user
// ---------------------------------------------------------------------------

// entryGetTweetsByUser returns one page of a user's own tweets.
//
// A failed read is not proof of deletion: unsupported storage or an unavailable
// object can also return nil. Keep membership intact here; explicit deletion
// removes the list entry on the author's root node.
//
// The author's session, when given, adds their private tweets. One this node no
// longer recognises is reported instead of returning a list without them.
func entryGetTweetsByUser(c *ctx) (any, error) {
	if _, err := c.callerUID(); err != nil {
		return respErrField(c, err), nil
	}
	userID := c.str("userid")
	appUserID := c.str("appuserid")
	pageNum := c.intParam("pn", 0)
	pageSize := c.intParam("ps", 0)

	readSid, err := c.openMimei("", userID, verLast)
	if err != nil {
		return respErrField(c, err), nil
	}
	defer c.closeMimei(readSid)

	offset := int(pageNum * pageSize)
	batch, err := c.zrevrange(readSid, userTweetList, offset, offset+int(pageSize)-1)
	if err != nil {
		return respErrField(c, err), nil
	}

	tweets := make([]any, 0, len(batch))
	originalTweets := []any{}
	validIDs := []any{}

	for _, pair := range batch {
		tweetID := pair.Member
		if tweetID == "" {
			tweets = append(tweets, nil)
			continue
		}
		tweet, _ := toMap(c.fetchTweetV2(tweetID, appUserID))
		if tweet == nil {
			// Preserve the scanned slot and its membership when the read fails,
			// or when the tweet is private and the caller is not its author.
			tweets = append(tweets, nil)
			continue
		}
		validIDs = append(validIDs, tweetID)
		if originalID := mapStr(tweet, "originalTweetId"); originalID != "" {
			if original := c.fetchTweetV2(originalID, appUserID); original != nil {
				originalTweets = append(originalTweets, original)
			}
		}
		tweets = append(tweets, tweet)
	}

	return c.wrapPassthrough(map[string]any{
		"success":        true,
		"tweets":         tweets,
		"originalTweets": originalTweets,
		"tidList":        validIDs,
	}), nil
}

// respErrField reports a timeline failure. Legacy callers received the message
// under "error" rather than "message".
func respErrField(c *ctx, err error) any {
	c.failf(err)
	if c.isV2() {
		return respErr(err)
	}
	return map[string]any{"success": false, "error": err.Error()}
}

// ---------------------------------------------------------------------------
// get_tweet_feed
// ---------------------------------------------------------------------------

// entryGetTweetFeed returns one page of the timeline assembled from the people
// a user follows.
//
// Missing tweets become null rather than triggering a network fetch: a feed
// read that blocks on DHT recovery would stall the whole page.
//
// The optional "known" parameter is a JSON array of tweet ids the client
// already holds. A slot whose id is known is answered with the stub
// {"mid": id, "known": true} instead of the tweet object, which skips the
// tweet read (and its original's) that dominates the cost of a page. The page
// keeps one entry per slot either way, so the "fewer than ps entries means no
// more" rule is unchanged. A known tweet that has since gone private is still
// answered with a stub; the client sees the change when it re-reads the page
// without "known".
func entryGetTweetFeed(c *ctx) (any, error) {
	userID := c.str("userid")
	appUserID := c.str("appuserid")
	pageNum := c.intParam("pn", 0)
	pageSize := c.intParam("ps", 0)
	known, err := parseKnownTweetIDs(c.str("known"))
	if err != nil {
		return respErrField(c, err), nil
	}

	readSid, err := c.openMimei("", userID, verLast)
	if err != nil {
		return respErrField(c, err), nil
	}
	defer c.closeMimei(readSid)

	offset := int(pageNum * pageSize)
	batch, err := c.zrevrange(readSid, userFollowingsTweets, offset, offset+int(pageSize)-1)
	if err != nil {
		return respErrField(c, err), nil
	}

	tweets := make([]any, 0, len(batch))
	originalTweets := []any{}
	for _, pair := range batch {
		tweetID := pair.Member
		if tweetID == "" {
			tweets = append(tweets, nil)
			continue
		}
		if known[tweetID] {
			tweets = append(tweets, map[string]any{"mid": tweetID, "known": true})
			continue
		}
		tweet, _ := toMap(c.fetchTweetV2(tweetID, appUserID))
		if tweet == nil || mapBool(tweet, "isPrivate") {
			tweets = append(tweets, nil)
			continue
		}
		if originalID := mapStr(tweet, "originalTweetId"); originalID != "" {
			if original := c.fetchTweetV2(originalID, appUserID); original != nil {
				originalTweets = append(originalTweets, original)
			}
		}
		tweets = append(tweets, tweet)
	}

	return c.wrapPassthrough(map[string]any{
		"success":        true,
		"tweets":         tweets,
		"originalTweets": originalTweets,
	}), nil
}

// parseKnownTweetIDs reads get_tweet_feed's optional "known" list. Absent means
// none known. A value that is not an array of strings is rejected rather than
// read as empty, so a client bug shows up as an error instead of full pages.
func parseKnownTweetIDs(raw string) (map[string]bool, error) {
	if raw == "" {
		return nil, nil
	}
	items, err := jsonParseArray(raw)
	if err != nil {
		return nil, fmt.Errorf("known must be an array of tweet ids")
	}
	known := make(map[string]bool, len(items))
	for _, item := range items {
		id, ok := item.(string)
		if !ok || id == "" {
			return nil, fmt.Errorf("known must be an array of tweet ids")
		}
		known[id] = true
	}
	return known, nil
}

// ---------------------------------------------------------------------------
// get_pinned_tweets
// ---------------------------------------------------------------------------

// entryGetPinnedTweets returns a user's pinned tweets, each with the time it
// was pinned. A pin with an unavailable tweet is omitted from the response.
// An unrecognised session is reported, as in get_tweets_by_user.
func entryGetPinnedTweets(c *ctx) (any, error) {
	if _, err := c.callerUID(); err != nil {
		return c.wrapErrList(err), nil
	}
	userID := c.str("userid")
	appUserID := c.str("appuserid")

	readSid, err := c.openMimei("", userID, verLast)
	if err != nil {
		return c.wrapErrList(err), nil
	}
	defer c.closeMimei(readSid)

	tweetIDs, err := c.hkeys(readSid, userPinnedTweets)
	if err != nil {
		return c.wrapErrList(err), nil
	}

	result := []any{}
	for _, tweetID := range tweetIDs {
		pinnedAt, err := c.hget(readSid, userPinnedTweets, tweetID)
		if err != nil {
			return c.wrapErrList(err), nil
		}
		if tweet := c.fetchTweetV2(tweetID, appUserID); tweet != nil {
			result = append(result, map[string]any{
				"tweet":     tweet,
				"timestamp": toString(pinnedAt),
			})
		}
	}
	return c.wrap(result), nil
}

// ---------------------------------------------------------------------------
// toggle_pinned_tweet
// ---------------------------------------------------------------------------

// entryTogglePinnedTweet pins or unpins a tweet on the user's profile and
// returns the resulting state.
func entryTogglePinnedTweet(c *ctx) (any, error) {
	tweetID := c.str("tweetid")
	appUserID := c.str("appuserid")

	// The pinned list is part of the profile, which lives on its root node.
	if err := c.requireRootNode(appUserID); err != nil {
		return c.wrapErrBool(err), nil
	}
	if err := c.requireOwner(appUserID); err != nil {
		return c.wrapErrBool(err), nil
	}

	authSid, err := c.authSid()
	if err != nil {
		return c.wrapErrBool(err), nil
	}
	userSid, err := c.openMimei(authSid, appUserID, verCur)
	if err != nil {
		return c.wrapErrBool(err), nil
	}
	defer c.closeMimei(userSid)

	pinned, err := c.hhas(userSid, userPinnedTweets, tweetID)
	if err != nil {
		return c.wrapErrBool(err), nil
	}
	if pinned {
		if err := c.hdel(userSid, userPinnedTweets, tweetID); err != nil {
			return c.wrapErrBool(err), nil
		}
	} else {
		if err := c.hset(userSid, userPinnedTweets, tweetID, nowMillis()); err != nil {
			return c.wrapErrBool(err), nil
		}
	}

	if err := c.backupDelRef(authSid, appUserID, ""); err != nil {
		c.errorf("Failed to backup/publish user %s: %v", appUserID, err)
	} else if err := c.mimeiPublish(authSid, appUserID); err != nil {
		c.errorf("Failed to backup/publish user %s: %v", appUserID, err)
	}

	return c.wrapPinned(!pinned), nil
}

// wrapPinned reports the new pinned state, naming it for v2 callers.
func (c *ctx) wrapPinned(result any) any {
	if c.isV2() {
		if b, ok := result.(bool); ok {
			return respOK(map[string]any{"isPinned": b})
		}
		if m, ok := toMap(result); ok {
			if _, isEnvelope := m["success"]; isEnvelope {
				return m
			}
		}
		return respOK(result)
	}
	return result
}

// wrapErrBool reports a toggle failure. Legacy callers read the result as a
// boolean, so a failure is reported as false.
func (c *ctx) wrapErrBool(err error) any {
	c.failf(err)
	if c.isV2() {
		return respErr(err)
	}
	return false
}

// ---------------------------------------------------------------------------
// retweet_added / retweet_removed
// ---------------------------------------------------------------------------

// entryRetweetAdded records a retweet against the tweet that was retweeted,
// called by the retweeting user on their own root node.
func entryRetweetAdded(c *ctx) (any, error) {
	return c.toggleRetweetList(true)
}

// entryRetweetRemoved removes a retweet record from the original tweet, called
// by the retweeting user on their own root node.
func entryRetweetRemoved(c *ctx) (any, error) {
	return c.toggleRetweetList(false)
}

// toggleRetweetList asks the original author's node to record or clear a
// retweet. There is no user-side list for retweets — the retweet itself is a
// tweet on the retweeter's node — so the entry is a verified delegation and
// nothing else.
func (c *ctx) toggleRetweetList(add bool) (any, error) {
	retweetID := c.str("retweetid")
	tweetID := c.str("tweetid")
	appUserID := c.str("appuserid")
	authorID := c.str("authorid")

	// The retweeter's session was issued by this node, the retweeter's root.
	if err := c.requireRootNode(appUserID); err != nil {
		return c.wrapErr(err), nil
	}
	if err := c.requireOwner(appUserID); err != nil {
		return c.wrapErr(err), nil
	}

	if retweetID == "" || tweetID == "" || authorID == "" {
		return c.wrapErr(fmt.Errorf("Missing retweet ID, original tweet ID, or author ID")), nil
	}
	authorHost := c.str("hostid")
	if add {
		// Older clients still register after posting. Verify the same committed
		// object and timeline membership that add_tweet commits before delegation.
		retweet, err := c.loadTweet(retweetID)
		if err != nil {
			return c.wrapErr(err), nil
		}
		if retweet == nil || retweet.authorID() != appUserID || retweet.originalTweetID() != tweetID {
			return c.wrapErr(fmt.Errorf("Retweet does not match the original or the requester")), nil
		}
		listed, err := c.listedInCommitted(appUserID, userTweetList, retweetID)
		if err != nil {
			return c.wrapErr(err), nil
		}
		if !listed {
			return c.wrapErr(fmt.Errorf("Retweet is not in the author's committed timeline")), nil
		}
		ownerID, err := c.originalRetweetStorageAuthor(tweetID, retweet.originalAuthorID())
		if err != nil {
			return c.wrapErr(err), nil
		}
		if authorID != ownerID {
			authorHost = ""
		}
		authorID = ownerID
	}

	authSid, err := c.authSid()
	if err != nil {
		return c.wrapErr(err), nil
	}
	updated, err := c.delegateRetweet(authSid, appUserID, retweetID, tweetID, authorID, authorHost, "", add)
	if err != nil {
		return c.wrapErr(err), nil
	}
	return c.wrapRetweet(updated), nil
}

// deliverQuoteRetweetState uses the quoted parent for the card and the source
// comment for its own engagement count. The comment is stored on its immediate
// parent's author's root, even when the parent is itself a comment.
func (c *ctx) deliverQuoteRetweetState(authSid, actorID, retweetID string, retweet tweetObj, originalHost string) {
	if source := retweet.commentRetweetSource(); source != nil {
		c.deliverRetweetState(authSid, actorID, retweetID, retweet.originalTweetID(), retweet.originalAuthorID(), "", "")
		retweet = source
	}
	originalID, originalAuthorID := retweet.originalTweetID(), retweet.originalAuthorID()
	if commentID := retweet.quotedCommentID(); commentID != "" {
		c.deliverRetweetState(authSid, actorID, retweetID, commentID, originalAuthorID, originalHost, originalID)
	}
	ownerID, err := c.originalRetweetStorageAuthor(originalID, originalAuthorID)
	if err != nil {
		c.warnf("original retweet update failed after commit userId=%s retweetId=%s originalId=%s: %v", actorID, retweetID, originalID, err)
		return
	}
	if ownerID != originalAuthorID {
		originalHost = ""
	}
	c.deliverRetweetState(authSid, actorID, retweetID, originalID, ownerID, originalHost, "")
}

// Creation, edits and deletion can finish in either order at the peer. Read
// committed quote targets as well as timeline membership before and after delivery.
func (c *ctx) deliverRetweetState(authSid, actorID, retweetID, tweetID, authorID, hostID, expectedParentID string) {
	wanted, err := c.committedRetweetReferences(actorID, retweetID, tweetID)
	for err == nil {
		if _, err = c.delegateRetweet(authSid, actorID, retweetID, tweetID, authorID, hostID, expectedParentID, wanted); err != nil {
			break
		}
		c.infof("retweet record confirmed userId=%s retweetId=%s tweetId=%s present=%t", actorID, retweetID, tweetID, wanted)
		next, readErr := c.committedRetweetReferences(actorID, retweetID, tweetID)
		if readErr == nil && next == wanted {
			return
		}
		wanted, err = next, readErr
	}
	c.warnf("retweet update failed after commit userId=%s retweetId=%s tweetId=%s: %v", actorID, retweetID, tweetID, err)
}

func (c *ctx) committedRetweetReferences(actorID, retweetID, targetID string) (bool, error) {
	listed, err := c.listedInCommitted(actorID, userTweetList, retweetID)
	if err != nil || !listed {
		return false, err
	}
	retweet, err := c.loadTweet(retweetID)
	if err != nil {
		return false, err
	}
	source := retweet.commentRetweetSource()
	return retweet.originalTweetID() == targetID || retweet.quotedCommentID() == targetID ||
		source.originalTweetID() == targetID || source.quotedCommentID() == targetID, nil
}

// A local copy can identify a comment's storage author. Otherwise the recorded
// original author identifies the ordinary tweet's root. The peer verifies the
// placement before mutating its own data.
func (c *ctx) originalRetweetStorageAuthor(tweetID, authorID string) (string, error) {
	original, err := c.loadTweet(tweetID)
	if err == nil && original != nil {
		return c.tweetStorageAuthor(original, tweetID, "")
	}
	if authorID == "" {
		return "", fmt.Errorf("Original tweet author not found")
	}
	return authorID, nil
}

func (c *ctx) delegateRetweet(authSid, actorID, retweetID, tweetID, authorID, authorHost, expectedParentID string, add bool) (map[string]any, error) {
	if authorHost == "" {
		var err error
		authorHost, err = c.userHostID(authorID)
		if err != nil {
			return nil, err
		}
		if authorHost == "" {
			return nil, fmt.Errorf("Root not found for original tweet author %s", authorID)
		}
	}
	params := map[string]string{
		"tweetid":   tweetID,
		"authorid":  authorID,
		"userid":    actorID,
		"retweetid": retweetID,
		"wanted":    boolParam(add),
	}
	if expectedParentID != "" {
		params["parenttweetid"] = expectedParentID
	}
	peerReply, err := c.callPeerEntry(authSid, authorHost, "apply_retweet", params)
	if err != nil {
		return nil, err
	}
	peer, _ := toMap(peerReply)
	if !mapBool(peer, "success") {
		message := firstNonEmpty(mapStr(peer, "message"), mapStr(peer, "error"), "Retweet update not confirmed")
		return nil, fmt.Errorf("node %s: %s", authorHost, message)
	}
	updated, ok := toMap(peer["tweet"])
	if !ok || updated == nil {
		return nil, fmt.Errorf("Node %s returned no updated original tweet", authorHost)
	}
	return updated, nil
}

// entryApplyRetweet performs the tweet-side half on the original author's root
// node, with the same peer guard as the engagement entries. The list is keyed
// by retweet id rather than by user, because one user can retweet the same
// tweet more than once.
func entryApplyRetweet(c *ctx) (any, error) {
	c.debugf("peer request: sid=%t nodeappcode=%t author=%q",
		c.sid() != "", c.str("nodeappcode") != "", c.str("author"))

	retweetID := c.str("retweetid")
	tweetID := c.str("tweetid")
	userID := c.str("userid")
	authorID := c.str("authorid")
	add := c.boolParam("wanted")

	if retweetID == "" || tweetID == "" || userID == "" || authorID == "" {
		return respFail("Missing retweet, original tweet, or user ID"), nil
	}
	if err := c.requirePeerCall(userID); err != nil {
		return respErr(err), nil
	}
	if err := c.requireRootNode(authorID); err != nil {
		return respErr(err), nil
	}
	tweet, err := c.loadTweet(tweetID)
	if err != nil {
		return respErr(err), nil
	}
	if tweet == nil {
		return respFail("Tweet not found"), nil
	}
	if expected := c.str("parenttweetid"); expected != "" && mapStr(tweet, "parentTweetId") != expected {
		return respFail("Quoted comment does not belong to the original tweet"), nil
	}
	if err := c.requireTweetStorageAuthor(tweet, tweetID, authorID); err != nil {
		return respErr(err), nil
	}

	authSid, err := c.authSid()
	if err != nil {
		return respErr(err), nil
	}
	tweetSid, err := c.openMimei(authSid, tweetID, verCur)
	if err != nil {
		return respErr(err), nil
	}
	defer c.closeMimei(tweetSid)

	// A record belongs to the user it names. Another user's node may neither
	// clear it nor take it over; an absent record is simply added or left
	// absent, which keeps both requests safe to repeat.
	recorded, err := c.hget(tweetSid, tweetRetweetList, retweetID)
	if err != nil {
		return respErr(err), nil
	}
	owner := toString(recorded)
	if owner != "" && owner != userID {
		return respErr(fmt.Errorf("This retweet record belongs to another user")), nil
	}

	// Prepare the reply before writing. Count this request only when it
	// changes membership in the writable list.
	updatedTweet, ok := toMap(c.fetchTweetV2(tweetID, userID))
	if !ok {
		return respFail("Could not read the original tweet before updating the retweet list"), nil
	}
	count, err := c.hlen(tweetSid, tweetRetweetList)
	if err != nil {
		return respErr(err), nil
	}

	if add && owner == "" {
		if err := c.hset(tweetSid, tweetRetweetList, retweetID, userID); err != nil {
			return respErr(err), nil
		}
		count++
	} else if !add && owner != "" {
		if err := c.hdel(tweetSid, tweetRetweetList, retweetID); err != nil {
			return respErr(err), nil
		}
		count--
	}
	updatedTweet["retweetCount"] = count
	// The reply was read before this change. Report the user's own flag as the
	// list now stands: removing one retweet leaves it set if they hold another.
	retweeted, err := c.retweetedBy(tweetSid, userID)
	if err != nil {
		return respErr(err), nil
	}
	if flags, ok := updatedTweet["favorites"].([]any); ok && len(flags) == 3 {
		flags[2] = retweeted
	}

	if err := c.backupDelRef(authSid, tweetID, ""); err != nil {
		return respErr(err), nil
	}
	if err := c.mimeiPublish(authSid, tweetID); err != nil {
		c.warnf("publish %s failed: %v", tweetID, err)
	}

	return c.wrapPassthrough(map[string]any{
		"success": true,
		"tweet":   updatedTweet,
	}), nil
}

// wrapRetweet wraps the refreshed tweet a retweet change produced.
func (c *ctx) wrapRetweet(result any) any {
	if c.isV2() {
		if result == nil {
			message := "Retweet operation failed"
			if strings.HasSuffix(c.entry, "_removed") {
				message = "Retweet removal failed"
			}
			return respFail(message)
		}
		if m, ok := toMap(result); ok {
			if _, isEnvelope := m["success"]; isEnvelope {
				return m
			}
		}
		return respOK(result)
	}
	return result
}
