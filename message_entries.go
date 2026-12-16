// message_entries.go — direct messages.
//
// Each user has a message Mimei of their own, derived deterministically from
// their id so any node can address it without a lookup. Inside it, one sorted
// set and one hash per correspondent:
//
//	Zset  <otherUserId>              server timestamp -> same timestamp as member
//	Hash  <otherUserId>[timestamp]   the message itself
//
// Sending delivers to the recipient's node first through message_incoming,
// then records the sender's copy through message_outgoing. Each copy can be
// written again with the same request ID without creating a second message.
//
// Two indicators drive the unread badge, both on the recipient's Mimei:
//
//	incoming_message_indicator  hash: sender -> newest message timestamp
//	read_message_indicator      zset: sender -> when this user last read them
//
// A sender whose newest message is later than the last read time has something
// unread. Timestamps are taken from the node, not the client, so a client with a
// wrong clock cannot make its messages permanently unread or permanently read.
//
// The store cannot enumerate its own keys, so a third index lists the
// conversations themselves, for restoring a client's chat list:
//
//	conversation_index  hash: other user -> newest message timestamp, both directions
package lapp

import (
	"fmt"
	"sort"

	"Leither/lapi"
)

// messageScanLimit bounds how many messages one fetch returns.
const messageScanLimit = 1000

const messageRequestStamps = "message_request_stamps"
const messageRequestIDLimit = 128

// Preserve existing Database and File message identities. New message stores
// use the Database identity, regardless of the owner's storage format.
//
// Stores are private to the application author. Rights are set when an object is
// created; asking for an existing store here does not change its rights.
func (c *ctx) messageMimeiID(authSid, userID string) (string, error) {
	mark := userID + "_" + userMessageMimei
	legacy, err := c.api.MMCreate(authSid, c.appID(), appExtMessage, mark, mimeiTypeDatabase, rightPrivate)
	if err != nil {
		return "", err
	}
	current, err := c.fileObjectID(authSid, "messages", mark)
	if err != nil {
		return "", err
	}
	oldExists, err := c.identityExists(authSid, legacy)
	if err != nil {
		return "", err
	}
	newExists, err := c.identityExists(authSid, current)
	if err != nil {
		return "", err
	}
	if oldExists && newExists {
		return "", fmt.Errorf("Conflicting message store identities for %s", userID)
	}
	if newExists {
		return current, nil
	}
	return legacy, nil
}

// ---------------------------------------------------------------------------
// message_outgoing
// ---------------------------------------------------------------------------

// entryMessageOutgoing stores the sender's copy of a message and delivers the
// recipient's copy, called on the sender's own root node.
//
// The recipient's half is the delivery itself, so it happens first, and a peer
// refusal or unreachable recipient node fails the whole entry — unlike the
// best-effort follower side — leaving nothing in the sender's store. The
// client surfaces the failure and may send again.
func entryMessageOutgoing(c *ctx) (any, error) {
	senderID := c.str("userid")
	receiptID := c.str("receiptid")

	msg, err := c.obj("msg")
	if err != nil {
		return c.wrapErrBool(err), nil
	}

	requestID := firstNonEmpty(c.str("requestid"), mapStr(msg, "id"))
	if len(requestID) > messageRequestIDLimit {
		return c.wrapErrBool(fmt.Errorf("Message request ID is too long")), nil
	}

	// The sender's message store lives on their root node, so this must be that
	// node. The legacy reply to either rejection is a bare false; the log names
	// which one it was.
	if err := c.requireRootNode(senderID); err != nil {
		return false, nil
	}
	if err := c.requireOwner(senderID); err != nil {
		return c.wrapErrBool(err), nil
	}

	authSid, err := c.authSid()
	if err != nil {
		return c.wrapErrBool(err), nil
	}

	// Deliver the recipient's copy on their node first, through the guarded
	// peer path, and store the sender's copy only once that has succeeded: a
	// send the recipient's node refused or never received must not sit in the
	// sender's history as though it had gone out. An account this node has
	// never seen is pulled once so its root can be resolved.
	recipientRoot, err := c.userRootNode(receiptID)
	if err != nil {
		return c.wrapErrBool(err), nil
	}
	reply, err := c.callPeerEntry(authSid, recipientRoot, "message_incoming", map[string]string{
		"senderid":  senderID,
		"receiptid": receiptID,
		"msg":       c.str("msg"),
		"requestid": requestID,
	})
	if err != nil {
		c.errorf("deliver to %s failed: %v", receiptID, err)
		return c.wrapSent(false), nil
	}
	if m, ok := toMap(reply); !ok || !mapBool(m, "success") {
		message := firstNonEmpty(mapStr(m, "message"), mapStr(m, "error"))
		c.errorf("deliver to %s refused: %s", receiptID, message)
		return c.wrapSent(false), nil
	}

	if err := c.storeMessage(authSid, senderID, receiptID, requestID, msg, false); err != nil {
		return c.wrapErrBool(err), nil
	}
	return c.wrapSent(true), nil
}

// wrapSent reports whether a message was stored.
func (c *ctx) wrapSent(result any) any {
	if !c.isV2() {
		return result
	}
	if b, ok := result.(bool); ok {
		return map[string]any{"success": b, "data": map[string]any{"sent": b}}
	}
	if m, ok := toMap(result); ok {
		if _, isEnvelope := m["success"]; isEnvelope {
			return m
		}
	}
	return respOK(result)
}

// ---------------------------------------------------------------------------
// message_incoming
// ---------------------------------------------------------------------------

// entryMessageIncoming stores the recipient's copy of a message and marks the
// sender as having something new. It is the second half of a send, reached from
// message_outgoing on the sender's node, and is not part of the client surface:
// only the sender's own root node may ask, so no client writes into anyone
// else's store.
func entryMessageIncoming(c *ctx) (any, error) {
	c.debugf("peer request: sid=%t nodeappcode=%t author=%q",
		c.sid() != "", c.str("nodeappcode") != "", c.str("author"))

	senderID := c.str("senderid")
	receiptID := c.str("receiptid")

	msg, err := c.obj("msg")
	if err != nil {
		return c.wrapErrString(err), nil
	}

	// The recipient's message store lives on their root node, so this must be
	// that node.
	if err := c.requireRootNode(receiptID); err != nil {
		return map[string]any{"success": false, "error": "User host not found"}, nil
	}

	// Only the sender's own root may deliver here: the platform-injected node
	// app code names it, and a sender this node has never seen is pulled once
	// so their root can be resolved.
	if err := c.requirePeerCall(senderID); err != nil {
		return c.wrapErrString(err), nil
	}

	authSid, err := c.authSid()
	if err != nil {
		return c.wrapErrString(err), nil
	}
	requestID := firstNonEmpty(c.str("requestid"), mapStr(msg, "id"))
	if len(requestID) > messageRequestIDLimit {
		return c.wrapErrString(fmt.Errorf("Message request ID is too long")), nil
	}
	if err := c.storeMessage(authSid, receiptID, senderID, requestID, msg, true); err != nil {
		return c.wrapErrString(err), nil
	}
	return c.wrapPassthrough(map[string]any{"success": true}), nil
}

// storeMessage uses the same node-assigned stamp for every attempt at writing
// one copy. The request index and message are backed up in the same MiMei.
//
// Both ids have been checked by the calling entry. The message is the client's
// own JSON, and clients show its authorId as the sender, so the checked ids are
// written over whatever it claims.
func (c *ctx) storeMessage(authSid, ownerID, otherID, requestID string, msg map[string]any, incoming bool) error {
	msgMid, err := c.messageMimeiID(authSid, ownerID)
	if err != nil {
		return err
	}
	msgSid, err := c.openMimei(authSid, msgMid, verCur)
	if err != nil {
		return err
	}
	defer c.closeMimei(msgSid)

	member, err := c.messageStamp(msgSid, otherID, requestID, incoming)
	if err != nil {
		return err
	}
	stamp, ok := toInt64(member)
	if !ok {
		return fmt.Errorf("Invalid stored message stamp")
	}

	stored, err := c.hhas(msgSid, otherID, member)
	if err != nil {
		return err
	}
	if !stored {
		msg["stamp"] = member
		msg["authorId"], msg["receiptId"] = ownerID, otherID
		if incoming {
			msg["authorId"], msg["receiptId"] = otherID, ownerID
		}
		if err := c.zadd(msgSid, otherID, stamp, member); err != nil {
			return err
		}
		if err := c.hset(msgSid, otherID, member, msg); err != nil {
			return err
		}
	}

	if err := c.advanceStamp(msgSid, userConversations, otherID, member, stamp); err != nil {
		return err
	}
	if incoming {
		if err := c.advanceStamp(msgSid, userLastIncomingMsg, otherID, member, stamp); err != nil {
			return err
		}
	}
	return c.backupDelRef(authSid, msgMid, "")
}

// advanceStamp records member as other's newest stamp in an indicator hash,
// unless a later one is already there (a retry stores an older message again).
func (c *ctx) advanceStamp(msgSid, key, otherID, member string, stamp int64) error {
	newest, err := c.hget(msgSid, key, otherID)
	if err != nil {
		return err
	}
	if current, _ := toInt64(newest); stamp <= current {
		return nil
	}
	return c.hset(msgSid, key, otherID, member)
}

func (c *ctx) messageStamp(msgSid, otherID, requestID string, incoming bool) (string, error) {
	var requestKey string
	if requestID != "" {
		// Self-messages also need distinct keys for the two copies.
		requestKey = jsonStringify([]any{incoming, otherID, requestID})
		value, err := c.hget(msgSid, messageRequestStamps, requestKey)
		if err != nil {
			return "", err
		}
		if value != nil {
			return toString(value), nil
		}
	}

	for stamp := nowMillis(); ; stamp++ {
		member := toString(stamp)
		stored, err := c.hhas(msgSid, otherID, member)
		if err != nil {
			return "", err
		}
		if stored {
			continue
		}
		if requestKey != "" {
			if err := c.hset(msgSid, messageRequestStamps, requestKey, member); err != nil {
				return "", err
			}
		}
		return member, nil
	}
}

// ---------------------------------------------------------------------------
// message_check
// ---------------------------------------------------------------------------

// entryMessageCheck reports the newest unread message from each correspondent,
// for notifications. It does not mark anything read; only message_fetch does.
// The reply carries the messages themselves, so only their owner may ask.
func entryMessageCheck(c *ctx) (any, error) {
	userID := c.str("userid")
	if err := c.requireOwner(userID); err != nil {
		return c.wrapErrList(err), nil
	}

	authSid, err := c.authSid()
	if err != nil {
		return c.wrapErrList(err), nil
	}
	msgMid, err := c.messageMimeiID(authSid, userID)
	if err != nil {
		return c.wrapErrList(err), nil
	}

	exists, err := c.hasCommittedVersion(authSid, msgMid)
	if err != nil {
		return c.wrapErrList(err), nil
	}
	if !exists {
		remote, err := c.identityExists(authSid, msgMid)
		if err != nil {
			return c.wrapErrList(err), nil
		}
		if remote {
			return c.wrapErrList(fmt.Errorf("Message history is not available on this node")), nil
		}
		return c.wrapPassthrough([]any{}), nil
	}

	// Guests may not read a message store, so it is opened as the author.
	msgSid, err := c.openMimei(authSid, msgMid, verLast)
	if err != nil {
		return c.wrapErrList(err), nil
	}
	defer c.closeMimei(msgSid)

	senders, err := c.hkeys(msgSid, userLastIncomingMsg)
	if err != nil {
		return c.wrapErrList(err), nil
	}

	unread := []any{}
	for _, senderID := range senders {
		// A sender never read from has no entry in the read indicator, which
		// leaves the last-read time at zero so every message counts as unread.
		lastRead := int64(0)
		rank, err := c.zrank(msgSid, userLastFetchMsg, senderID)
		if err != nil {
			return c.wrapErrList(err), nil
		}
		if rank > -1 {
			lastRead, err = c.zscore(msgSid, userLastFetchMsg, senderID)
			if err != nil {
				return c.wrapErrList(err), nil
			}
		}

		newest, err := c.hget(msgSid, userLastIncomingMsg, senderID)
		if err != nil {
			return c.wrapErrList(err), nil
		}
		newestStamp, ok := toInt64(newest)
		if !ok || newestStamp <= lastRead {
			continue
		}
		message, err := c.hget(msgSid, senderID, toString(newest))
		if err != nil {
			return c.wrapErrList(err), nil
		}
		if message == nil {
			continue
		}
		c.debugf("NEW MESSAGE from %s at %d", senderID, newestStamp)
		unread = append(unread, message)
	}
	return c.wrapPassthrough(unread), nil
}

// ---------------------------------------------------------------------------
// message_fetch
// ---------------------------------------------------------------------------

// entryMessageFetch returns everything received from one correspondent since
// the last fetch, and marks that conversation read.
func entryMessageFetch(c *ctx) (any, error) {
	userID := c.str("userid")
	senderID := c.str("senderid")

	// Marking the conversation read writes to the user's message store, so this
	// must be their root node.
	if err := c.requireRootNode(userID); err != nil {
		return c.wrapErrList(fmt.Errorf("User not found or missing host")), nil
	}
	if err := c.requireOwner(userID); err != nil {
		return c.wrapErrList(err), nil
	}

	authSid, err := c.authSid()
	if err != nil {
		return c.wrapErrList(err), nil
	}
	msgMid, err := c.messageMimeiID(authSid, userID)
	if err != nil {
		return c.wrapErrList(err), nil
	}
	msgSid, err := c.openMimei(authSid, msgMid, verCur)
	if err != nil {
		return c.wrapErrList(err), nil
	}
	defer c.closeMimei(msgSid)

	lastRead := int64(0)
	rank, err := c.zrank(msgSid, userLastFetchMsg, senderID)
	if err != nil {
		return c.wrapErrList(err), nil
	}
	if rank > -1 {
		lastRead, err = c.zscore(msgSid, userLastFetchMsg, senderID)
		if err != nil {
			return c.wrapErrList(err), nil
		}
	}

	// The window starts one past the last read time so a message stamped
	// exactly at that moment is not delivered twice.
	now := nowMillis()
	stamps, err := c.zrangebyscore(msgSid, senderID, lastRead+1, now, 0, messageScanLimit)
	if err != nil {
		return c.wrapErrList(err), nil
	}

	messages := []any{}
	for _, stamp := range stamps {
		// This conversation holds both sides; only the sender's half is keyed
		// under their id here.
		message, err := c.hget(msgSid, senderID, stamp.Member)
		if err != nil {
			return c.wrapErrList(err), nil
		}
		if message == nil {
			continue
		}
		c.debugf("userId=%s fetched message from senderId=%s", userID, senderID)
		messages = append(messages, message)
	}

	// Marking read uses the same instant that bounded the query, so a message
	// arriving mid-fetch stays unread rather than being skipped.
	if err := c.zadd(msgSid, userLastFetchMsg, now, senderID); err != nil {
		return c.wrapErrList(err), nil
	}
	if err := c.backupDelRef(authSid, msgMid, ""); err != nil {
		return c.wrapErrList(err), nil
	}
	return c.wrapPassthrough(messages), nil
}

// ---------------------------------------------------------------------------
// message_conversations
// ---------------------------------------------------------------------------

// openOwnMessageStore opens the caller's message store for an entry that only
// the account's owner may use, on its root node, where the store is written.
func (c *ctx) openOwnMessageStore(userID string) (authSid, msgMid, msgSid string, err error) {
	if err = c.requireRootNode(userID); err != nil {
		return
	}
	if err = c.requireOwner(userID); err != nil {
		return
	}
	if authSid, err = c.authSid(); err != nil {
		return
	}
	if msgMid, err = c.messageMimeiID(authSid, userID); err != nil {
		return
	}
	msgSid, err = c.openMimei(authSid, msgMid, verCur)
	return
}

// buildConversationIndex fills conversation_index once for a store written
// before the index existed. Correspondents come from the two places that name
// them: the incoming indicator (everyone who ever sent the user a message) and
// the request index (every copy stored with a request ID, in either direction).
// Only a correspondent with messages still stored is listed. It reports whether
// it wrote anything, so the caller knows to commit.
func (c *ctx) buildConversationIndex(msgSid string) (bool, error) {
	built, err := c.getValue(msgSid, userConversationsBuilt)
	if err != nil || built != nil {
		return false, err
	}

	others := map[string]bool{}
	senders, err := c.hkeys(msgSid, userLastIncomingMsg)
	if err != nil {
		return false, err
	}
	for _, sender := range senders {
		others[sender] = true
	}
	requests, err := c.hkeys(msgSid, messageRequestStamps)
	if err != nil {
		return false, err
	}
	for _, request := range requests {
		// Written by messageStamp as [incoming, otherID, requestID].
		parts, err := jsonParseArray(request)
		if err != nil || len(parts) != 3 {
			return false, fmt.Errorf("Invalid message request key %q", request)
		}
		others[toString(parts[1])] = true
	}

	for otherID := range others {
		newest, err := c.zrevrange(msgSid, otherID, 0, 0)
		if err != nil {
			return false, err
		}
		if len(newest) == 0 {
			continue
		}
		if err := c.advanceStamp(msgSid, userConversations, otherID, newest[0].Member, newest[0].Score); err != nil {
			return false, err
		}
	}
	return true, c.setValue(msgSid, userConversationsBuilt, true)
}

// entryMessageConversations returns the newest message of every conversation
// stored for the user, newest conversation first — what a client needs to
// rebuild its chat list. It does not mark anything read.
func entryMessageConversations(c *ctx) (any, error) {
	userID := c.str("userid")
	authSid, msgMid, msgSid, err := c.openOwnMessageStore(userID)
	if err != nil {
		return c.wrapErrList(err), nil
	}
	defer c.closeMimei(msgSid)

	wrote, err := c.buildConversationIndex(msgSid)
	if err != nil {
		return c.wrapErrList(err), nil
	}
	if wrote {
		if err := c.backupDelRef(authSid, msgMid, ""); err != nil {
			return c.wrapErrList(err), nil
		}
	}

	others, err := c.hkeys(msgSid, userConversations)
	if err != nil {
		return c.wrapErrList(err), nil
	}
	type newestMessage struct {
		stamp   int64
		message any
	}
	newestMessages := []newestMessage{}
	for _, otherID := range others {
		newest, err := c.zrevrange(msgSid, otherID, 0, 0)
		if err != nil {
			return c.wrapErrList(err), nil
		}
		if len(newest) == 0 {
			continue
		}
		message, err := c.hget(msgSid, otherID, newest[0].Member)
		if err != nil {
			return c.wrapErrList(err), nil
		}
		if message == nil {
			continue
		}
		newestMessages = append(newestMessages, newestMessage{newest[0].Score, message})
	}
	sort.Slice(newestMessages, func(i, j int) bool {
		return newestMessages[i].stamp > newestMessages[j].stamp
	})
	messages := make([]any, 0, len(newestMessages))
	for _, m := range newestMessages {
		messages = append(messages, m.message)
	}
	return c.wrapPassthrough(messages), nil
}

// ---------------------------------------------------------------------------
// message_history
// ---------------------------------------------------------------------------

// messageHistoryMaxPage bounds one page of message_history.
const messageHistoryMaxPage = 100

// entryMessageHistory returns one page of a conversation, both directions,
// newest first: page pn holds messages pn*ps .. pn*ps+ps-1 counting back from
// the newest. With before (milliseconds), the count starts at the newest
// message stored before that time instead, so a client can page back from the
// oldest message it holds without its cache lining up with the store. It does
// not mark anything read; message_fetch still does that.
func entryMessageHistory(c *ctx) (any, error) {
	userID := c.str("userid")
	otherID := c.str("otherid")
	if otherID == "" {
		return c.wrapErrList(fmt.Errorf("Missing otherid")), nil
	}
	pn := int(c.intParam("pn", 0))
	ps := int(c.intParam("ps", 20))
	before := c.intParam("before", 0)
	if pn < 0 || ps < 1 || ps > messageHistoryMaxPage || before < 0 {
		return c.wrapErrList(fmt.Errorf("Invalid page")), nil
	}

	_, _, msgSid, err := c.openOwnMessageStore(userID)
	if err != nil {
		return c.wrapErrList(err), nil
	}
	defer c.closeMimei(msgSid)

	start := pn * ps
	var stamps []lapi.ScorePair
	if before > 0 {
		stamps, err = c.zrevrangebyscore(msgSid, otherID, 0, before-1, start, ps)
	} else {
		stamps, err = c.zrevrange(msgSid, otherID, start, start+ps-1)
	}
	if err != nil {
		return c.wrapErrList(err), nil
	}
	messages := []any{}
	for _, stamp := range stamps {
		message, err := c.hget(msgSid, otherID, stamp.Member)
		if err != nil {
			return c.wrapErrList(err), nil
		}
		if message == nil {
			continue
		}
		messages = append(messages, message)
	}
	return c.wrapPassthrough(messages), nil
}

// ---------------------------------------------------------------------------
// message_delete
// ---------------------------------------------------------------------------

// entryMessageDelete deletes the caller's copy of one conversation: every
// message in it, both directions, and its entries in the conversation, unread
// and read indicators. The correspondent's copy is theirs and is untouched; a
// later message from either side starts the conversation again.
//
// The request index is left alone: it only maps a send's request ID to its
// stamp so a retry is not stored twice, and it lists no conversation once the
// conversation's messages are gone.
func entryMessageDelete(c *ctx) (any, error) {
	userID := c.str("userid")
	otherID := c.str("otherid")
	if otherID == "" {
		return c.wrapErrBool(fmt.Errorf("Missing otherid")), nil
	}

	authSid, msgMid, msgSid, err := c.openOwnMessageStore(userID)
	if err != nil {
		return c.wrapErrBool(err), nil
	}
	defer c.closeMimei(msgSid)

	// Build the index first, so a store written before it cannot list this
	// conversation again from the request index afterwards.
	if _, err := c.buildConversationIndex(msgSid); err != nil {
		return c.wrapErrBool(err), nil
	}

	stamps, err := c.zrange(msgSid, otherID, 0, -1)
	if err != nil {
		return c.wrapErrBool(err), nil
	}
	members := make([]string, 0, len(stamps))
	for _, stamp := range stamps {
		members = append(members, stamp.Member)
	}
	fields, err := c.hkeys(msgSid, otherID)
	if err != nil {
		return c.wrapErrBool(err), nil
	}
	if len(members) > 0 {
		if err := c.zrem(msgSid, otherID, members...); err != nil {
			return c.wrapErrBool(err), nil
		}
	}
	if len(fields) > 0 {
		if err := c.hdel(msgSid, otherID, fields...); err != nil {
			return c.wrapErrBool(err), nil
		}
	}
	if err := c.hdel(msgSid, userConversations, otherID); err != nil {
		return c.wrapErrBool(err), nil
	}
	if err := c.hdel(msgSid, userLastIncomingMsg, otherID); err != nil {
		return c.wrapErrBool(err), nil
	}
	if err := c.zrem(msgSid, userLastFetchMsg, otherID); err != nil {
		return c.wrapErrBool(err), nil
	}
	if err := c.backupDelRef(authSid, msgMid, ""); err != nil {
		return c.wrapErrBool(err), nil
	}
	return c.wrapPassthrough(true), nil
}
