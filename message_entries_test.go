package lapp

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"Leither/lapi"
)

// message_outgoing on the sender's root stores the sender's copy and delivers
// the recipient's copy through the guarded peer path; a refused or unreachable
// recipient fails the whole send, because the recipient's copy is the delivery.
func TestMessageOutgoingDeliversThroughPeer(t *testing.T) {
	api := newCommentAPI("nodeA")
	api.addUser("sender", "nodeA", "uid-sender")
	api.addUser("receipt", "nodeB", "uid-receipt")
	api.authorSid, api.authorUID = "author-session", "uid-author"
	api.sessions["author-session"] = "uid-author"
	api.sessions["sid-sender"] = "uid-sender"
	api.reply = map[string]any{"success": true}

	params := map[string]string{
		"userid":    "sender",
		"receiptid": "receipt",
		"requestid": "same-send",
		reqUserSid:  "sid-sender",
		"msg":       `{"content":"hi","authorId":"sender","receiptId":"receipt"}`,
	}
	ret, err := entryMessageOutgoing(commentCtx(api, "message_outgoing", params))
	if err != nil {
		t.Fatalf("message_outgoing returned error: %v", err)
	}
	if m, ok := toMap(ret); !ok || !mapBool(m, "success") {
		t.Fatalf("send failed: %#v", ret)
	}
	if api.remote == nil || api.remote.entry != "message_incoming" {
		t.Fatalf("no delivery delegation: %#v", api.remote)
	}
	req := api.remote.req
	if req["senderid"] != "sender" || req["receiptid"] != "receipt" || req["sid"] != "author-session" || req["requestid"] != "same-send" {
		t.Fatalf("delivery params wrong: %#v", req)
	}
	if !hasCall(api, "zadd:receipt") || !hasCall(api, "hset:mid-") || !strings.Contains(strings.Join(api.calls, " "), "/receipt/") {
		t.Fatalf("sender's copy not stored, calls: %v", api.calls)
	}
	if len(filterCalls(api, "stamped:")) != 1 {
		t.Fatalf("stored copies do not carry the delivery stamp, calls: %v", api.calls)
	}

	api.calls = nil
	ret, err = entryMessageOutgoing(commentCtx(api, "message_outgoing", params))
	if m, ok := toMap(ret); err != nil || !ok || !mapBool(m, "success") {
		t.Fatalf("retry failed: reply=%#v, error=%v", ret, err)
	}
	if hasCall(api, "zadd:") || len(filterCalls(api, "stamped:")) != 0 {
		t.Fatalf("retry wrote a duplicate sender copy: %v", api.calls)
	}

	// A peer refusal fails the send rather than leaving it half-delivered,
	// and nothing is written to the sender's store.
	api.remote = nil
	api.calls = nil
	api.reply = map[string]any{"success": false, "message": "Not called from a peer node"}
	ret, _ = entryMessageOutgoing(commentCtx(api, "message_outgoing", map[string]string{
		"userid":    "sender",
		"receiptid": "receipt",
		"msg":       `{"content":"hi","authorId":"sender","receiptId":"receipt"}`,
	}))
	if m, ok := toMap(ret); !ok || mapBool(m, "success") {
		t.Fatalf("refused delivery still reported success: %#v", ret)
	}
	if hasCall(api, "zadd:") || hasCall(api, "hset:") || hasCall(api, "backup:") {
		t.Fatalf("a refused send left a copy in the sender's store, calls: %v", api.calls)
	}
}

// message_incoming is peer-only: a bare client call never writes into the
// recipient's store; the sender's root passes the guard, and an unknown sender
// is pulled once so their root can be resolved.
func TestMessageIncomingPeerGuard(t *testing.T) {
	api := newCommentAPI("nodeB")
	api.addUser("receipt", "nodeB", "uid-receipt")
	api.addUser("sender", "nodeA", "uid-sender")
	api.authorSid, api.authorUID = "author-session", "uid-author"
	api.sessions["author-session"] = "uid-author"
	api.absent["sender"] = true
	api.codes["code-node"] = map[string]string{"nodeid": "nodeA", "forapp": "aid-test"}

	params := map[string]string{
		"senderid":    "sender",
		"receiptid":   "receipt",
		"nodeappcode": "code-node",
		"requestid":   "same-send",
		"msg":         `{"content":"hi","authorId":"sender","receiptId":"receipt"}`,
	}
	ret, err := entryMessageIncoming(commentCtx(api, "message_incoming", params))
	if err != nil {
		t.Fatalf("returned error: %v", err)
	}
	if m, ok := toMap(ret); !ok || !mapBool(m, "success") {
		t.Fatalf("guarded delivery failed: %#v", ret)
	}
	if !hasCall(api, "sync:sender") {
		t.Fatalf("absent sender not pulled, calls: %v", api.calls)
	}
	if !strings.Contains(strings.Join(api.calls, " "), "/"+userLastIncomingMsg+"/sender") {
		t.Fatalf("incoming indicator not written, calls: %v", api.calls)
	}

	api.calls = nil
	ret, err = entryMessageIncoming(commentCtx(api, "message_incoming", params))
	if m, ok := toMap(ret); err != nil || !ok || !mapBool(m, "success") {
		t.Fatalf("retry failed: reply=%#v, error=%v", ret, err)
	}
	if hasCall(api, "zadd:") || len(filterCalls(api, "stamped:")) != 0 || hasCall(api, "/"+userLastIncomingMsg+"/") {
		t.Fatalf("retry stored a duplicate or changed the unread indicator: %v", api.calls)
	}

	api.calls = nil
	api.hashFields = map[string]bool{}
	ret, _ = entryMessageIncoming(commentCtx(api, "message_incoming", map[string]string{
		"senderid":  "sender",
		"receiptid": "receipt",
		"msg":       `{"content":"hi","authorId":"sender","receiptId":"receipt"}`,
	}))
	if m, ok := toMap(ret); ok && mapBool(m, "success") {
		t.Fatalf("bare client call wrote into the recipient's store: %#v", ret)
	}
	if ok, msg := replyMessage(t, ret); ok || msg != "Not called from a peer node" {
		t.Fatalf("bare call: reply %t / %s, want peer refusal", ok, msg)
	}
	if len(api.calls) != 0 {
		t.Fatalf("refused delivery still wrote: %v", api.calls)
	}

	// A code naming any other node is refused too.
	api.codes["code-wrong"] = map[string]string{"nodeid": "nodeZ", "forapp": "aid-test"}
	ret, _ = entryMessageIncoming(commentCtx(api, "message_incoming", map[string]string{
		"senderid":    "sender",
		"receiptid":   "receipt",
		"nodeappcode": "code-wrong",
		"msg":         `{"content":"hi","authorId":"sender","receiptId":"receipt"}`,
	}))
	if m, ok := toMap(ret); ok && mapBool(m, "success") {
		t.Fatalf("foreign node passed the guard: %#v", ret)
	}
}

// The message-store fixture below adds the reads the conversation entries
// need on top of the shared commentAPI: field listing, plain keys and an
// oldest-first range.

func (a *commentAPI) Hkeys(mmsid, key string) ([]string, error) {
	prefix := strings.TrimPrefix(mmsid, "open:") + "/" + key + "/"
	keys := []string{}
	for id, present := range a.hashFields {
		if present && strings.HasPrefix(id, prefix) {
			keys = append(keys, strings.TrimPrefix(id, prefix))
		}
	}
	return keys, nil
}

func (a *commentAPI) Set(mmsid, key string, value any) error {
	a.calls = append(a.calls, "set:"+key)
	// Keep what was written, not a map the caller may go on changing.
	if object, ok := value.(map[string]any); ok {
		written := map[string]any{}
		for field, v := range object {
			written[field] = v
		}
		value = written
	}
	a.hashValues[strings.TrimPrefix(mmsid, "open:")+"/"+key] = value
	return nil
}

func (a *commentAPI) Zrevrangebyscore(mmsid, key string, min, max int64, offset, count int) ([]lapi.ScorePair, error) {
	pairs, _ := a.Zrevrange(mmsid, key, 0, -1)
	return fileScoreWindow(pairs, min, max, offset, count), nil
}

func (a *commentAPI) Zrange(mmsid, key string, start, stop int) ([]lapi.ScorePair, error) {
	members := a.members[strings.TrimPrefix(mmsid, "open:")+"/"+key]
	pairs := make([]lapi.ScorePair, 0, len(members))
	for i, member := range members {
		pairs = append(pairs, lapi.ScorePair{Score: memberScore(member, i), Member: member})
	}
	return fileScoreRange(pairs, start, stop), nil
}

// Zrank answers for members that are not in the set, the only case the message
// tests reach: a correspondent nothing has been read from.
func (a *commentAPI) Zrank(mmsid, key, member string) (int64, error) {
	if slices.Contains(a.members[strings.TrimPrefix(mmsid, "open:")+"/"+key], member) {
		return 0, fmt.Errorf("Zrank: %s is in the set, which this double does not rank", member)
	}
	return -1, nil
}

const ownerMessageStore = "mid-" + appExtMessage + "-owner_" + userMessageMimei

func messageOwnerAPI() *commentAPI {
	api := newCommentAPI("nodeA")
	api.addUser("owner", "nodeA", "uid-owner")
	api.sessions["owner-session"] = "uid-owner"
	api.sessions["other-session"] = "uid-other"
	api.authorSid, api.authorUID = "author-session", "uid-author"
	api.sessions["author-session"] = "uid-author"
	return api
}

func ownerParams(extra map[string]string) map[string]string {
	params := map[string]string{"userid": "owner", "usersid": "owner-session"}
	for k, v := range extra {
		params[k] = v
	}
	return params
}

func storeTestMessage(t *testing.T, api *commentAPI, otherID, requestID string, incoming bool) {
	t.Helper()
	c := commentCtx(api, "message_outgoing", nil)
	msg := map[string]any{"content": requestID, "authorId": "owner", "receiptId": otherID}
	if incoming {
		msg["authorId"], msg["receiptId"] = otherID, "owner"
	}
	if err := c.storeMessage("author-session", "owner", otherID, requestID, msg, incoming); err != nil {
		t.Fatalf("storeMessage: %v", err)
	}
}

func replyMessages(t *testing.T, ret any) []any {
	t.Helper()
	m, ok := toMap(ret)
	if !ok || !mapBool(m, "success") {
		t.Fatalf("reply failed: %#v", ret)
	}
	list, ok := m["data"].([]any)
	if !ok {
		t.Fatalf("reply carries no list: %#v", ret)
	}
	return list
}

func messageContents(list []any) []string {
	out := []string{}
	for _, item := range list {
		m, _ := toMap(item)
		out = append(out, mapStr(m, "content"))
	}
	return out
}

// Every stored copy, sent or received, lists its conversation, so the chat list
// can be rebuilt from the server.
func TestMessageConversationsListsBothDirections(t *testing.T) {
	api := messageOwnerAPI()
	storeTestMessage(t, api, "alice", "from-alice", true)
	storeTestMessage(t, api, "bob", "to-bob-1", false)
	storeTestMessage(t, api, "bob", "to-bob-2", false)

	ret, err := entryMessageConversations(commentCtx(api, "message_conversations", ownerParams(nil)))
	if err != nil {
		t.Fatalf("returned error: %v", err)
	}
	got := messageContents(replyMessages(t, ret))
	slices.Sort(got)
	if want := []string{"from-alice", "to-bob-2"}; !slices.Equal(got, want) {
		t.Fatalf("conversations = %v, want newest of each: %v", got, want)
	}
}

// A store written before the index existed is indexed once, from the incoming
// indicator and the request index; a correspondent with no messages left is not.
func TestMessageConversationsIndexesOlderStore(t *testing.T) {
	api := messageOwnerAPI()
	seed := func(otherID, stamp string) {
		api.list(ownerMessageStore, otherID, stamp)
		id := ownerMessageStore + "/" + otherID + "/" + stamp
		api.hashFields[id] = true
		api.hashValues[id] = map[string]any{"content": otherID + "-" + stamp}
	}
	field := func(key, field string) {
		api.hashFields[ownerMessageStore+"/"+key+"/"+field] = true
	}
	seed("alice", "100")
	field(userLastIncomingMsg, "alice")
	seed("bob", "200")
	field(messageRequestStamps, jsonStringify([]any{false, "bob", "req-1"}))
	field(messageRequestStamps, jsonStringify([]any{false, "gone", "req-2"}))

	ret, _ := entryMessageConversations(commentCtx(api, "message_conversations", ownerParams(nil)))
	got := messageContents(replyMessages(t, ret))
	slices.Sort(got)
	if want := []string{"alice-100", "bob-200"}; !slices.Equal(got, want) {
		t.Fatalf("conversations = %v, want %v", got, want)
	}
	if !hasCall(api, "set:"+userConversationsBuilt) || !hasCall(api, "backup:") {
		t.Fatalf("index not built and committed, calls: %v", api.calls)
	}
	if api.hashFields[ownerMessageStore+"/"+userConversations+"/gone"] {
		t.Fatalf("a correspondent without messages was indexed")
	}

	api.calls = nil
	entryMessageConversations(commentCtx(api, "message_conversations", ownerParams(nil)))
	if hasCall(api, "set:") || hasCall(api, "backup:") {
		t.Fatalf("index rebuilt on a second read: %v", api.calls)
	}
}

// message_history pages one conversation newest first, without marking it read.
func TestMessageHistoryPagesNewestFirst(t *testing.T) {
	api := messageOwnerAPI()
	storeTestMessage(t, api, "carol", "m1", true)
	storeTestMessage(t, api, "carol", "m2", false)
	storeTestMessage(t, api, "carol", "m3", true)
	api.calls = nil

	page := func(pn string) []string {
		ret, err := entryMessageHistory(commentCtx(api, "message_history", ownerParams(map[string]string{
			"otherid": "carol", "pn": pn, "ps": "2",
		})))
		if err != nil {
			t.Fatalf("returned error: %v", err)
		}
		return messageContents(replyMessages(t, ret))
	}
	if got := page("0"); !slices.Equal(got, []string{"m3", "m2"}) {
		t.Fatalf("page 0 = %v", got)
	}
	if got := page("1"); !slices.Equal(got, []string{"m1"}) {
		t.Fatalf("page 1 = %v", got)
	}
	if hasCall(api, "zadd:") || hasCall(api, "hset:") || hasCall(api, "backup:") {
		t.Fatalf("history wrote to the store: %v", api.calls)
	}
}

// With before, history pages back from the newest message stored before that
// time, whatever the client already holds.
func TestMessageHistoryPagesBeforeTime(t *testing.T) {
	api := messageOwnerAPI()
	for _, stamp := range []string{"100", "200", "300", "400"} {
		api.list(ownerMessageStore, "carol", stamp)
		id := ownerMessageStore + "/carol/" + stamp
		api.hashFields[id] = true
		api.hashValues[id] = map[string]any{"content": stamp}
	}
	page := func(before, pn string) []string {
		ret, _ := entryMessageHistory(commentCtx(api, "message_history", ownerParams(map[string]string{
			"otherid": "carol", "before": before, "pn": pn, "ps": "2",
		})))
		return messageContents(replyMessages(t, ret))
	}
	if got := page("300", "0"); !slices.Equal(got, []string{"200", "100"}) {
		t.Fatalf("before 300 = %v, want [200 100]", got)
	}
	if got := page("301", "1"); !slices.Equal(got, []string{"100"}) {
		t.Fatalf("before 301, page 1 = %v, want [100]", got)
	}
	if got := page("100", "0"); len(got) != 0 {
		t.Fatalf("before the first message = %v, want none", got)
	}
}

// message_delete removes the caller's copy of one conversation and nothing
// else, and only the account's owner may ask.
func TestMessageDeleteRemovesOwnCopy(t *testing.T) {
	api := messageOwnerAPI()
	storeTestMessage(t, api, "alice", "a1", true)
	storeTestMessage(t, api, "alice", "a2", false)
	storeTestMessage(t, api, "bob", "b1", true)

	ret, _ := entryMessageDelete(commentCtx(api, "message_delete", map[string]string{
		"userid": "owner", "usersid": "other-session", "otherid": "alice",
	}))
	if m, ok := toMap(ret); ok && mapBool(m, "success") {
		t.Fatalf("another account deleted the owner's conversation: %#v", ret)
	}

	api.calls = nil
	ret, err := entryMessageDelete(commentCtx(api, "message_delete", ownerParams(map[string]string{"otherid": "alice"})))
	if m, ok := toMap(ret); err != nil || !ok || !mapBool(m, "success") {
		t.Fatalf("delete failed: reply=%#v, error=%v", ret, err)
	}
	if len(api.members[ownerMessageStore+"/alice"]) != 0 {
		t.Fatalf("messages left in the conversation: %v", api.members[ownerMessageStore+"/alice"])
	}
	for id, present := range api.hashFields {
		if present && strings.Contains(id, "/alice") && !strings.Contains(id, messageRequestStamps) {
			t.Fatalf("conversation entry left behind: %s", id)
		}
	}
	if !hasCall(api, "backup:") {
		t.Fatalf("delete not committed, calls: %v", api.calls)
	}

	ret, _ = entryMessageConversations(commentCtx(api, "message_conversations", ownerParams(nil)))
	if got := messageContents(replyMessages(t, ret)); !slices.Equal(got, []string{"b1"}) {
		t.Fatalf("conversations after delete = %v, want [b1]", got)
	}
}

// A message store is created private, so message_check, which reads it without
// marking anything read, has to open it as the author.
func TestMessageStoreIsClosedToGuests(t *testing.T) {
	api := messageOwnerAPI()
	storeTestMessage(t, api, "alice", "from-alice", true)
	if right := api.createRights[appExtMessage+"/owner_"+userMessageMimei]; right != rightPrivate {
		t.Fatalf("message store created with rights %#x, want %#x", right, rightPrivate)
	}

	api.committed[ownerMessageStore] = true
	ret, err := entryMessageCheck(commentCtx(api, "message_check", ownerParams(nil)))
	if err != nil {
		t.Fatalf("returned error: %v", err)
	}
	if got := messageContents(replyMessages(t, ret)); !slices.Equal(got, []string{"from-alice"}) {
		t.Fatalf("unread = %v, want the stored message", got)
	}
	if sid := api.opened[ownerMessageStore]; sid != "author-session" {
		t.Fatalf("message_check opened the store as %q, want the author", sid)
	}
}

// The sender and recipient a client writes into a message are claims. Both
// copies name the accounts the entry checked, because clients show authorId.
func TestStoredMessageNamesCheckedSender(t *testing.T) {
	for _, incoming := range []bool{false, true} {
		api := messageOwnerAPI()
		c := commentCtx(api, "message_outgoing", nil)
		msg := map[string]any{"content": "hi", "authorId": "victim", "receiptId": "victim"}
		if err := c.storeMessage("author-session", "owner", "alice", "send-1", msg, incoming); err != nil {
			t.Fatalf("storeMessage: %v", err)
		}
		ret, err := entryMessageHistory(commentCtx(api, "message_history", ownerParams(map[string]string{"otherid": "alice"})))
		if err != nil {
			t.Fatalf("returned error: %v", err)
		}
		stored, _ := toMap(replyMessages(t, ret)[0])
		author, receipt := "owner", "alice"
		if incoming {
			author, receipt = receipt, author
		}
		if mapStr(stored, "authorId") != author || mapStr(stored, "receiptId") != receipt {
			t.Fatalf("incoming=%t: stored %v -> %v, want %s -> %s", incoming,
				stored["authorId"], stored["receiptId"], author, receipt)
		}
	}
}

// message_check returns message text, so naming an account is not enough to
// read what is waiting for it, and a refused caller leaves nothing behind.
func TestMessageCheckIsOwnerOnly(t *testing.T) {
	for name, sid := range map[string]string{"no session": "", "another user": "other-session", "unknown session": "gone"} {
		api := messageOwnerAPI()
		storeTestMessage(t, api, "alice", "from-alice", true)
		api.committed[ownerMessageStore] = true
		api.calls = nil

		ret, err := entryMessageCheck(commentCtx(api, "message_check", map[string]string{"userid": "owner", "usersid": sid}))
		if err != nil {
			t.Fatalf("%s: returned error: %v", name, err)
		}
		ok, message := replyMessage(t, ret)
		if ok || strings.Contains(jsonStringify(ret), "from-alice") {
			t.Fatalf("%s: read the owner's messages: %#v", name, ret)
		}
		// Clients sign in again on this exact message.
		if name != "another user" && message != errSessionInvalid {
			t.Fatalf("%s: message = %q, want %q", name, message, errSessionInvalid)
		}
		if len(api.calls) != 0 {
			t.Fatalf("%s: a refused check touched the store: %v", name, api.calls)
		}
	}
}
