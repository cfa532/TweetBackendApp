package lapp

import (
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"testing"

	"Leither/lapi"
)

// This fixture serves every object as a database MiMei: mminfo reports no
// extension, so openMimei hands back the raw handle and reads go through Get.
// The write APIs are recorded rather than emulated; the tests assert the
// decisions the comment entries make (who may call, where the write goes) and
// not Leither's own storage behaviour.
type commentAPI struct {
	lapi.LApi

	node      string
	users     map[string]map[string]any
	tweets    map[string]map[string]any
	sessions  map[string]string // sid -> Leither uid
	codes     map[string]map[string]string
	authorSid string
	authorUID string

	// absent simulates an account this node holds no copy of: reading it
	// fails the way MMOpen does on the real node ("ver is empty"), until
	// MiMeiSync pulls it (syncErr makes even the pull fail).
	absent  map[string]bool
	pulled  map[string]bool
	syncErr error
	// warnings is every line logged at warn level.
	warnings []string
	// hashFields is the in-memory hash state behind Hhas/Hset/Hdel.
	hashFields map[string]bool
	// hashValues keeps what Hset stored, for the entries that read a field's
	// value rather than its presence.
	hashValues map[string]any
	// members is the in-memory sorted-set state behind Zadd/Zrem/Zrange,
	// keyed "<mid>/<list>"; committed names objects that already have a
	// committed version.
	members   map[string][]string
	committed map[string]bool

	createErr error
	// createRights is the rights each mark was last created with; opened is the
	// session each object was last opened under.
	createRights map[string]uint64
	opened       map[string]string
	// rights is what MMSetRight gave each object; a guest cannot open a
	// private one.
	rights map[string]uint64
	calls  []string
	hdels  []string
	remote *remoteCall
	reply  any
}

type remoteCall struct {
	entry      string
	req        map[string]string
	priorCalls []string
}

func newCommentAPI(node string) *commentAPI {
	return &commentAPI{
		node:       node,
		users:      map[string]map[string]any{},
		tweets:     map[string]map[string]any{},
		sessions:   map[string]string{},
		codes:      map[string]map[string]string{},
		absent:     map[string]bool{},
		pulled:     map[string]bool{},
		hashFields: map[string]bool{},
		hashValues: map[string]any{},
		members:    map[string][]string{},
		committed:  map[string]bool{},

		createRights: map[string]uint64{},
		opened:       map[string]string{},
		rights:       map[string]uint64{},
	}
}

// list puts a member into one of an object's sorted sets, as an earlier
// committed write would have.
func (a *commentAPI) list(mid, key, member string) {
	a.members[mid+"/"+key] = append(a.members[mid+"/"+key], member)
}

func (a *commentAPI) addUser(mid, host, authUID string) {
	a.users[mid] = map[string]any{"mid": mid, "hostIds": []string{host}, "authUid": authUID}
}

func (a *commentAPI) MMOpen(sid, mid, ver string, opt ...string) (string, error) {
	a.opened[mid] = sid
	if sid == "" && a.rights[mid] == rightPrivate {
		return "", fmt.Errorf("MMOpen(%s): 1101:Permission denied", mid)
	}
	return "open:" + mid, nil
}
func (a *commentAPI) MMSetRight(sid, mid, member string, right uint64) error {
	a.calls = append(a.calls, "right:"+mid)
	if member == mid {
		a.rights[mid] = right
	}
	return nil
}
func (a *commentAPI) MMClose(string) error { return nil }
func (a *commentAPI) BELoginAsAuthor() (string, error) {
	return a.authorSid, nil
}
func (a *commentAPI) GetVar(sid, name string, args ...string) (any, error) {
	switch name {
	case "hostid":
		return a.node, nil
	case "userid":
		if uid, ok := a.sessions[sid]; ok {
			return uid, nil
		}
		return nil, fmt.Errorf("2:session id is not safe!")
	case "mminfo":
		return map[string]any{}, nil
	case "mmversions":
		// No committed versions unless a test says otherwise: message-store
		// identities resolve to the legacy id and open as database objects.
		if len(args) > 0 && a.committed[args[0]] {
			return []any{"1", "last"}, nil
		}
		return []any{}, nil
	}
	return nil, nil
}

// SessionGet answers the node app code resolver: codes minted by this node
// carry their minter's nodeid and the app they were minted for.
func (a *commentAPI) SessionGet(sid, key string) (any, error) {
	if code, ok := a.codes[sid]; ok {
		return code[key], nil
	}
	return nil, fmt.Errorf("2:session id is not safe!")
}
func (a *commentAPI) Get(mmsid, key string) (any, error) {
	mid := strings.TrimPrefix(mmsid, "open:")
	if a.absent[mid] && !a.pulled[mid] {
		return nil, fmt.Errorf("MMOpen(%s, last): OpenMM ver is empty", mid)
	}
	if key == ownerDataKey {
		return a.users[mid], nil
	}
	if key == tweetContentKey {
		return a.tweets[mid], nil
	}
	// Plain keys written through Set (see message_entries_test.go).
	return a.hashValues[mid+"/"+key], nil
}

// MiMeiSync stands in for the network pull that brings an absent account
// onto this node.
func (a *commentAPI) MiMeiSync(sid, dhts, mid string, param map[string]string) error {
	if a.syncErr != nil {
		return a.syncErr
	}
	a.calls = append(a.calls, "sync:"+mid)
	a.pulled[mid] = true
	return nil
}
func (a *commentAPI) MMCreate(sid, appid, ext, mark string, tp byte, right uint64) (string, error) {
	// The mark is recorded even when creation is made to fail, so tests can
	// assert which mark a submission carried.
	a.calls = append(a.calls, "create:"+mark)
	a.createRights[ext+"/"+mark] = right
	if a.createErr != nil {
		return "", a.createErr
	}
	// A deterministic mark resolves the same identity, "{{auto}}" mints a
	// fresh one — the property tweet and comment submission rely on. The ext
	// is part of the derived id so a message store's legacy Database identity
	// and its File identity stay distinct objects.
	if mark == "{{auto}}" {
		return "new-object", nil
	}
	return "mid-" + ext + "-" + mark, nil
}
func (a *commentAPI) Hdel(mmsid, key string, fields ...string) (int64, error) {
	for _, field := range fields {
		a.hdels = append(a.hdels, mmsid+"/"+key+"/"+field)
		delete(a.hashFields, strings.TrimPrefix(mmsid, "open:")+"/"+key+"/"+field)
	}
	return int64(len(fields)), nil
}
func (a *commentAPI) Zrem(mmsid, key string, members ...string) (int64, error) {
	a.calls = append(a.calls, "zrem:"+key)
	listKey := strings.TrimPrefix(mmsid, "open:") + "/" + key
	kept := a.members[listKey][:0]
	for _, existing := range a.members[listKey] {
		removed := false
		for _, member := range members {
			removed = removed || member == existing
		}
		if !removed {
			kept = append(kept, existing)
		}
	}
	a.members[listKey] = kept
	return int64(len(members)), nil
}

func (a *commentAPI) Zadd(mmsid, key string, args ...lapi.ScorePair) (int64, error) {
	a.calls = append(a.calls, "zadd:"+key)
	for _, pair := range args {
		a.list(strings.TrimPrefix(mmsid, "open:"), key, pair.Member)
	}
	return int64(len(args)), nil
}

// Members are ordered by insertion, so the most recently added is the newest.
// A numeric member (a message stamp) is its own score, as in the message store.
func (a *commentAPI) Zrevrange(mmsid, key string, start, stop int) ([]lapi.ScorePair, error) {
	members := a.members[strings.TrimPrefix(mmsid, "open:")+"/"+key]
	pairs := make([]lapi.ScorePair, 0, len(members))
	for i := len(members) - 1; i >= 0; i-- {
		pairs = append(pairs, lapi.ScorePair{Score: memberScore(members[i], i), Member: members[i]})
	}
	return fileScoreRange(pairs, start, stop), nil
}

func memberScore(member string, index int) int64 {
	if n, ok := toInt64(member); ok {
		return n
	}
	return int64(index)
}
func (a *commentAPI) Zcard(mmsid, key string) (int64, error) { return 3, nil }
func (a *commentAPI) MMAddRef(sid, mid string, fileids ...string) (int, error) {
	for _, child := range fileids {
		a.calls = append(a.calls, "addref:"+mid+":"+child)
	}
	return len(fileids), nil
}
func (a *commentAPI) MMDelRef(sid, mid string, children ...string) (int, error) {
	for _, child := range children {
		a.calls = append(a.calls, "delref:"+mid+":"+child)
	}
	return len(children), nil
}
func (a *commentAPI) MMDelVers(sid, mid string, vers ...string) (int64, error) {
	a.calls = append(a.calls, "delvers:"+mid)
	return 1, nil
}
func (a *commentAPI) MMBackup(sid, mid, memo string, opt ...string) (string, error) {
	a.calls = append(a.calls, "backup:"+mid)
	return "1", nil
}
func (a *commentAPI) MiMeiPublish(sid, dhts, mid string) ([]lapi.DhtReply, error) {
	return nil, nil
}
func (a *commentAPI) Trace(string, ...any) {}
func (a *commentAPI) Debug(string, ...any) {}
func (a *commentAPI) Info(string, ...any)  {}
func (a *commentAPI) Warn(format string, v ...any) {
	a.warnings = append(a.warnings, fmt.Sprintf(format, v...))
}
func (a *commentAPI) Error(string, ...any) {}

// The Files calls behind committing a File object. A submission that runs to
// completion commits the tweet it created. Record when the CID is committed.
func (a *commentAPI) FilesLs(sid, path string) ([]lapi.LsLink, error) {
	// A committed object's root holds its core record; scratch space is empty.
	if strings.HasPrefix(path, "mm://") && strings.HasSuffix(path, ":"+verLast+"/") {
		return []lapi.LsLink{{Name: "core.json"}}, nil
	}
	return nil, nil
}
func (a *commentAPI) FilesMkdir(sid, path string, flush bool) error { return nil }
func (a *commentAPI) FilesCopy(sid, src, dst string, flush bool) error {
	return nil
}
func (a *commentAPI) FilesRm(sid, path string, recursive, flush bool) error { return nil }
func (a *commentAPI) MFOpenTempFile(string) (string, error)                 { return "temp", nil }
func (a *commentAPI) MFSetData(h string, b []byte, offset int64) (int, error) {
	return len(b), nil
}
func (a *commentAPI) MFTemp2Ipfs(h, ref string) (string, error)   { return "image", nil }
func (a *commentAPI) MFTruncate(string, int64) error              { return nil }
func (a *commentAPI) MFTemp2Files(h, path string) (string, error) { return "file-cid", nil }
func (a *commentAPI) FilesFlush(sid, path string) (string, error) { return "root-cid", nil }
func (a *commentAPI) MFSetCid(sid, mid, cid string) (string, error) {
	a.calls = append(a.calls, "commit:"+mid)
	return "1", nil
}

// Opening a File object that already has a committed version reads its root
// and core record. The record names whichever object was asked for.
func (a *commentAPI) FilesStat(string, string) (*lapi.StatInfo, error) {
	return &lapi.StatInfo{Type: "directory", Hash: "root-cid"}, nil
}
func (a *commentAPI) MMOpenUrl(sid, url string) (string, error) {
	mid := strings.TrimPrefix(url, "mm://")
	if cut := strings.Index(mid, ":"+verLast); cut >= 0 {
		mid = mid[:cut]
	}
	return "core:" + mid, nil
}
func (a *commentAPI) MFGetSize(h string) (int64, error) {
	data, _ := a.MFGetData(h, 0, -1)
	return int64(len(data)), nil
}
func (a *commentAPI) MFGetData(h string, start int64, count int) ([]byte, error) {
	mid := strings.TrimPrefix(h, "core:")
	return []byte(jsonStringify(map[string]any{
		"schema": fileSchema, "kind": "tweet", "mid": mid,
		"value": a.tweets[mid],
	})), nil
}

// RunMApp stands in for the cross-node hop; a canned reply is returned.
func (a *commentAPI) RunMApp(entry string, req map[string]string, args []any, opts ...string) (any, error) {
	a.remote = &remoteCall{entry: entry, req: req, priorCalls: append([]string(nil), a.calls...)}
	if a.reply == nil {
		return nil, errors.New("no canned reply")
	}
	return a.reply, nil
}

func commentCtx(api *commentAPI, entry string, req map[string]string) *ctx {
	if req == nil {
		req = map[string]string{}
	}
	req["aid"] = "aid-test"
	req["ver"] = "last"
	req["version"] = "v2"
	return newCtx(api, entry, req, nil, io.Discard)
}

func replyMessage(t *testing.T, ret any) (bool, string) {
	t.Helper()
	m, ok := toMap(ret)
	if !ok {
		t.Fatalf("reply is not an object: %#v", ret)
	}
	return mapBool(m, "success"), mapStr(m, "message")
}

func hasCall(a *commentAPI, prefix string) bool {
	for _, call := range a.calls {
		if strings.HasPrefix(call, prefix) {
			return true
		}
	}
	return false
}

func filterCalls(a *commentAPI, prefix string) []string {
	var out []string
	for _, call := range a.calls {
		if strings.HasPrefix(call, prefix) {
			out = append(out, call)
		}
	}
	return out
}

// add_comment on the writer's root delegates the parent-side write to the
// parent author's node, carrying the author session the target verifies.
func TestAddCommentDelegatesToParentAuthorNode(t *testing.T) {
	api := newCommentAPI("nodeA")
	api.addUser("writer", "nodeA", "uid-writer")
	api.addUser("pauthor", "nodeB", "uid-pauthor")
	api.authorSid, api.authorUID = "author-session", "uid-author"
	api.sessions["author-session"] = "uid-author"
	api.sessions["sid-writer"] = "uid-writer"
	api.tweets["parent"] = map[string]any{"mid": "parent", "authorId": "pauthor"}
	api.reply = map[string]any{"success": true, "mid": "c1", "commentId": "c1", "count": int64(2)}

	ret, err := entryAddComment(commentCtx(api, "add_comment", map[string]string{
		"usersid":       "sid-writer",
		"tweetid":       "parent",
		"tweetauthorid": "pauthor",
		"comment":       `{"authorId":"writer","content":"hi"}`,
	}))
	if err != nil {
		t.Fatalf("add_comment returned error: %v", err)
	}
	if ok, msg := replyMessage(t, ret); !ok {
		t.Fatalf("add_comment failed: %s", msg)
	}
	if api.remote == nil {
		t.Fatal("no cross-node call was made")
	}
	if api.remote.entry != "apply_comment" {
		t.Fatalf("delegated to %s, want apply_comment", api.remote.entry)
	}
	req := api.remote.req
	if req["tweetid"] != "parent" || req["tweetauthorid"] != "pauthor" {
		t.Fatalf("delegation params wrong: %#v", req)
	}
	if req["sid"] != "author-session" {
		t.Fatalf("delegation carried sid %q, want the author session", req["sid"])
	}
	forwarded, perr := jsonParseObject(req["comment"])
	if perr != nil || mapStr(forwarded, "authorId") != "writer" {
		t.Fatalf("forwarded comment wrong: %s", req["comment"])
	}
}

// The quote half of a quote-comment is created on the writer's node, best
// effort, and the quote fields never reach the parent author's node.
func TestAddCommentStripsQuoteFieldsWhenRetweetCreationFails(t *testing.T) {
	api := newCommentAPI("nodeA")
	api.addUser("writer", "nodeA", "uid-writer")
	api.addUser("pauthor", "nodeB", "uid-pauthor")
	api.authorSid, api.authorUID = "author-session", "uid-author"
	api.sessions["author-session"] = "uid-author"
	api.sessions["sid-writer"] = "uid-writer"
	api.tweets["parent"] = map[string]any{"mid": "parent", "authorId": "pauthor"}
	api.createErr = errors.New("no object creation on this node")
	api.reply = map[string]any{"success": true, "mid": "c1", "commentId": "c1", "count": int64(1)}

	ret, err := entryAddComment(commentCtx(api, "add_comment", map[string]string{
		"usersid":       "sid-writer",
		"tweetid":       "parent",
		"tweetauthorid": "pauthor",
		"comment":       `{"authorId":"writer","content":"hi","originalTweetId":"q","originalAuthorId":"pauthor"}`,
	}))
	if err != nil {
		t.Fatalf("add_comment returned error: %v", err)
	}
	if ok, msg := replyMessage(t, ret); !ok {
		t.Fatalf("add_comment failed although the quote half is best effort: %s", msg)
	}
	forwarded, perr := jsonParseObject(api.remote.req["comment"])
	if perr != nil {
		t.Fatalf("forwarded comment is not JSON: %s", api.remote.req["comment"])
	}
	if _, has := forwarded["originalTweetId"]; has {
		t.Fatal("quote fields reached the parent author's node")
	}
}

// apply_comment is a peer entry: a request without the application author's
// session is refused before anything is written.
func TestApplyCommentRefusesClientCallers(t *testing.T) {
	api := newCommentAPI("nodeB")
	api.addUser("pauthor", "nodeB", "uid-pauthor")
	api.addUser("writer", "nodeA", "uid-writer")
	api.authorSid, api.authorUID = "author-session", "uid-author"
	api.sessions["author-session"] = "uid-author"
	api.sessions["sid-guest"] = "uid-guest"
	api.tweets["parent"] = map[string]any{"mid": "parent", "authorId": "pauthor"}

	for name, sid := range map[string]string{"no session": "", "user session": "sid-guest"} {
		ret, err := entryApplyComment(commentCtx(api, "apply_comment", map[string]string{
			"sid":           sid,
			"tweetid":       "parent",
			"tweetauthorid": "pauthor",
			"comment":       `{"authorId":"writer","content":"hi"}`,
		}))
		if err != nil {
			t.Fatalf("%s: returned error: %v", name, err)
		}
		if ok, msg := replyMessage(t, ret); ok || msg != "Not called from a peer node" {
			t.Fatalf("%s: reply %s / %s, want refusal", name, fmt.Sprint(ok), msg)
		}
	}
	if len(api.calls) != 0 {
		t.Fatalf("refused request still wrote: %v", api.calls)
	}
}

// The parent object must belong to the author the request names, and the
// request must be on that author's root node.
func TestApplyCommentChecksParentAuthor(t *testing.T) {
	api := newCommentAPI("nodeB")
	api.addUser("pauthor", "nodeB", "uid-pauthor")
	api.authorSid, api.authorUID = "author-session", "uid-author"
	api.sessions["author-session"] = "uid-author"
	api.tweets["parent"] = map[string]any{"mid": "parent", "authorId": "someone-else"}

	ret, err := entryApplyComment(commentCtx(api, "apply_comment", map[string]string{
		"sid":           "author-session",
		"tweetid":       "parent",
		"tweetauthorid": "pauthor",
		"comment":       `{"authorId":"writer","content":"hi"}`,
	}))
	if err != nil {
		t.Fatalf("returned error: %v", err)
	}
	if ok, msg := replyMessage(t, ret); ok || !strings.Contains(msg, "does not belong to the named author") {
		t.Fatalf("reply %s / %s, want parent/author mismatch refusal", fmt.Sprint(ok), msg)
	}

	// The same request on a node that is not the parent author's root is
	// refused before the parent object is even read.
	api.node = "nodeA"
	ret, err = entryApplyComment(commentCtx(api, "apply_comment", map[string]string{
		"sid":           "author-session",
		"tweetid":       "parent",
		"tweetauthorid": "pauthor",
		"comment":       `{"authorId":"writer","content":"hi"}`,
	}))
	if err != nil {
		t.Fatalf("returned error: %v", err)
	}
	if ok, msg := replyMessage(t, ret); ok || !strings.Contains(msg, "not the root node") {
		t.Fatalf("reply %s / %s, want root-node refusal", fmt.Sprint(ok), msg)
	}
}

// Only the comment's author, the parent's author and admin may delete; the authority
// check runs where the comment object lives.
func TestRemoveCommentAuthority(t *testing.T) {
	api := newCommentAPI("nodeB")
	api.addUser("pauthor", "nodeB", "uid-pauthor")
	api.addUser("writer", "nodeA", "uid-writer")
	api.addUser("stranger", "nodeC", "uid-stranger")
	api.authorSid, api.authorUID = "author-session", "uid-author"
	api.sessions["author-session"] = "uid-author"
	api.tweets["parent"] = map[string]any{"mid": "parent", "authorId": "pauthor"}
	api.tweets["c1"] = map[string]any{"mid": "c1", "authorId": "writer"}
	api.list("parent", tweetCommentList, "c1")

	base := func() map[string]string {
		return map[string]string{
			"sid":       "author-session",
			"author":    "uid-author",
			"tweetid":   "parent",
			"commentid": "c1",
		}
	}

	ret, err := entryRemoveComment(commentCtx(api, "remove_comment", withParam(base(), "appuserid", "writer")))
	if err != nil {
		t.Fatalf("comment author deletion returned error: %v", err)
	}
	if ok, msg := replyMessage(t, ret); !ok {
		t.Fatalf("comment author deletion failed: %s", msg)
	}
	for _, want := range []string{"delvers:c1", "delref:parent:c1", "zrem:" + tweetCommentList, "backup:parent"} {
		if !hasCall(api, want) {
			t.Fatalf("deletion missing %s, calls: %v", want, api.calls)
		}
	}

	// The deletion above took the entry out of the list; each case below
	// starts from a comment that is still attached.
	api.list("parent", tweetCommentList, "c1")
	ret, _ = entryRemoveComment(commentCtx(api, "remove_comment", withParam(base(), "appuserid", "stranger")))
	if ok, msg := replyMessage(t, ret); ok || !strings.Contains(msg, "may delete this comment") {
		t.Fatalf("third-party deletion: reply %s / %s, want refusal", fmt.Sprint(ok), msg)
	}

	// Admin may delete any comment.
	api.addUser("admin", "nodeC", "uid-admin")
	api.users["admin"]["username"] = adminUsername
	ret, _ = entryRemoveComment(commentCtx(api, "remove_comment", withParam(base(), "appuserid", "admin")))
	if ok, msg := replyMessage(t, ret); !ok {
		t.Fatalf("admin deletion failed: %s", msg)
	}
	api.list("parent", tweetCommentList, "c1")

	// A comment that no longer resolves leaves its list entry in the parent
	// author's data; only the parent's author may clean that up.
	ret, _ = entryRemoveComment(commentCtx(api, "remove_comment", withParam(base(), "appuserid", "pauthor")))
	if ok, msg := replyMessage(t, ret); !ok {
		t.Fatalf("parent author cleanup failed: %s", msg)
	}
	api.tweets["c1"] = nil
	api.list("parent", tweetCommentList, "c1")
	ret, _ = entryRemoveComment(commentCtx(api, "remove_comment", withParam(base(), "appuserid", "writer")))
	if ok, msg := replyMessage(t, ret); ok || msg != "Comment not found" {
		t.Fatalf("missing comment by non-owner: reply %s / %s, want Comment not found", fmt.Sprint(ok), msg)
	}
}

func withParam(params map[string]string, key, value string) map[string]string {
	params[key] = value
	return params
}

// A cross-node request arrives without sid (the forwarding node deletes it)
// and carries the platform-injected node app code. The code must name the
// delegating node — the comment writer's root; a code minted by anyone else,
// including an ordinary user, is refused before anything is written.
func TestApplyCommentCrossNodeNodeAppCode(t *testing.T) {
	api := newCommentAPI("nodeB")
	api.addUser("pauthor", "nodeB", "uid-pauthor")
	api.addUser("writer", "nodeA", "uid-writer")
	api.authorSid, api.authorUID = "author-session", "uid-author"
	api.sessions["author-session"] = "uid-author"
	api.tweets["parent"] = map[string]any{"mid": "parent", "authorId": "pauthor"}
	api.createErr = errors.New("stop after the guard")
	api.codes = map[string]map[string]string{
		"code-node":  {"nodeid": "nodeA", "forapp": "aid-test"},
		"code-wrong": {"nodeid": "nodeZ", "forapp": "aid-test"},
		"code-user":  {"nodeid": "uid-guest", "forapp": "aid-test"},
		"code-app":   {"nodeid": "nodeA", "forapp": "another-app"},
	}

	req := func(code string) map[string]string {
		return map[string]string{
			"tweetid":       "parent",
			"tweetauthorid": "pauthor",
			"nodeappcode":   code,
			"comment":       `{"authorId":"writer","content":"hi"}`,
		}
	}

	// The genuine delegating node passes the guard and the entry proceeds
	// until this fixture refuses to create the object.
	ret, err := entryApplyComment(commentCtx(api, "apply_comment", req("code-node")))
	if err != nil {
		t.Fatalf("returned error: %v", err)
	}
	if ok, msg := replyMessage(t, ret); ok || !strings.Contains(msg, "stop after the guard") {
		t.Fatalf("reply %s / %s, want the guard passed and creation failed", fmt.Sprint(ok), msg)
	}

	for name, code := range map[string]string{
		"another node": "code-wrong",
		"a user":       "code-user",
		"another app":  "code-app",
		"unknown code": "code-missing",
	} {
		ret, err := entryApplyComment(commentCtx(api, "apply_comment", req(code)))
		if err != nil {
			t.Fatalf("%s: returned error: %v", name, err)
		}
		if ok, msg := replyMessage(t, ret); ok || msg != "Not called from a peer node" {
			t.Fatalf("%s: reply %s / %s, want peer refusal", name, fmt.Sprint(ok), msg)
		}
	}
	// Every refused request fails at the guard, before any object is created
	// (the genuine attempt above is the only one that reached creation).
	for _, call := range api.calls {
		if strings.HasPrefix(call, "create:") && call != "create:{{auto}}" {
			t.Fatalf("refused request created an object: %v", api.calls)
		}
	}
	if len(api.calls) != 1 {
		t.Fatalf("expected only the genuine creation attempt, calls: %v", api.calls)
	}
}

// A commenter whose account this node has never seen arrives as an MMOpen
// error, not an empty record; their account is pulled once so their root —
// and with it the expected delegating node — can be resolved.
func TestApplyCommentPullsUnknownCommentAuthor(t *testing.T) {
	api := newCommentAPI("nodeB")
	api.addUser("pauthor", "nodeB", "uid-pauthor")
	api.addUser("writer", "nodeA", "uid-writer")
	api.authorSid, api.authorUID = "author-session", "uid-author"
	api.sessions["author-session"] = "uid-author"
	api.tweets["parent"] = map[string]any{"mid": "parent", "authorId": "pauthor"}
	api.codes["code-node"] = map[string]string{"nodeid": "nodeA", "forapp": "aid-test"}
	api.absent["writer"] = true
	api.createErr = errors.New("stop after the guard")

	ret, err := entryApplyComment(commentCtx(api, "apply_comment", map[string]string{
		"tweetid":       "parent",
		"tweetauthorid": "pauthor",
		"nodeappcode":   "code-node",
		"comment":       `{"authorId":"writer","content":"hi"}`,
	}))
	if err != nil {
		t.Fatalf("returned error: %v", err)
	}
	if !hasCall(api, "sync:writer") {
		t.Fatalf("absent writer was not pulled, calls: %v", api.calls)
	}
	if ok, msg := replyMessage(t, ret); ok || !strings.Contains(msg, "stop after the guard") {
		t.Fatalf("reply %s / %s, want the guard passed and creation failed", fmt.Sprint(ok), msg)
	}

	// A writer whose account cannot be pulled is refused before the guard.
	api.pulled = map[string]bool{}
	api.syncErr = errors.New("no provider")
	ret, _ = entryApplyComment(commentCtx(api, "apply_comment", map[string]string{
		"tweetid":       "parent",
		"tweetauthorid": "pauthor",
		"nodeappcode":   "code-node",
		"comment":       `{"authorId":"writer","content":"hi"}`,
	}))
	if ok, msg := replyMessage(t, ret); ok || msg != "User writer is not known here" {
		t.Fatalf("reply %s / %s, want unknown-user refusal", fmt.Sprint(ok), msg)
	}
}

func TestAddRetweetCommitsBeforePeerRefusal(t *testing.T) {
	api := newCommentAPI("nodeA")
	api.addUser("author", "nodeA", "uid-author")
	api.authorSid, api.authorUID = "author-session", "uid-author"
	api.sessions["sid-writer"] = "uid-author"
	api.reply = respFail("Original unavailable")
	retweetID := "mid-" + fileExtPrefix + "tweet-tweet:author:retweet-1"
	c := commentCtx(api, "add_tweet", map[string]string{
		"requestid":            "retweet-1",
		reqUserSid:             "sid-writer",
		"tweet":                `{"authorId":"author","originalTweetId":"original","originalAuthorId":"original-author"}`,
		"originalauthorhostid": "nodeB",
	})
	ret, err := entryAddTweet(c)
	reply, _ := toMap(ret)
	if err != nil || !mapBool(reply, "success") || mapStr(reply, "mid") != retweetID {
		t.Fatalf("expected the committed retweet ID after peer refusal, got %#v, err=%v", ret, err)
	}
	if _, ok := reply["originalRetweetCount"]; ok {
		t.Fatal("peer refusal returned an unconfirmed count")
	}
	if api.remote != nil || len(c.postCommit) != 1 {
		t.Fatal("retweet response waited for peer registration")
	}
	c.finishPostCommit(c.postCommit)
	if api.remote == nil || api.remote.entry != "apply_retweet" || api.remote.req[reqNodeID] != "nodeB" || api.remote.req["retweetid"] != retweetID {
		t.Fatalf("expected a registration on the original root, got %#v", api.remote)
	}
	prior := api.remote.priorCalls
	if !slices.Contains(prior, "commit:"+retweetID) || !slices.Contains(prior, "backup:author") {
		t.Fatalf("peer called before both local commits: %v", api.remote.priorCalls)
	}
}

// A submission's requestid names the object deterministically: the same id on
// a retry resolves the same tweet instead of creating a second one. Without
// one, a fresh id is minted, as before.
func TestAddTweetRequestidNamesTheTweet(t *testing.T) {
	api := newCommentAPI("nodeA")
	api.addUser("author", "nodeA", "uid-author")
	api.authorSid, api.authorUID = "author-session", "uid-author"
	api.sessions["sid-writer"] = "uid-author"
	api.createErr = errors.New("stop after creation")

	var firstReply any
	run := func(requestid string) {
		params := map[string]string{
			"tweet":    `{"authorId":"author","content":"hello"}`,
			reqUserSid: "sid-writer",
		}
		if requestid != "" {
			params["requestid"] = requestid
		}
		var err error
		firstReply, err = entryAddTweet(commentCtx(api, "add_tweet", params))
		if err != nil {
			t.Fatalf("add_tweet returned error: %v", err)
		}
	}

	run("req-1")
	run("req-1")
	run("")
	creates := make([]string, 0, 3)
	for _, call := range api.calls {
		if strings.HasPrefix(call, "create:") {
			creates = append(creates, strings.TrimPrefix(call, "create:"))
		}
	}
	// Two retries with the same requestid derive the same identity twice,
	// from a mark that also carries the kind and the author; a submission
	// without one asks for a fresh id.
	if len(creates) != 3 || creates[0] != "tweet:author:req-1" || creates[1] != "tweet:author:req-1" || creates[2] != "{{auto}}" {
		t.Fatalf("creation marks wrong: %v, first reply: %#v, calls: %v", creates, firstReply, api.calls)
	}
}

// The comment submission carries its requestid to the peer entry, which uses
// it as the comment object's mark.
func TestAddCommentCarriesRequestidToPeer(t *testing.T) {
	api := newCommentAPI("nodeA")
	api.addUser("writer", "nodeA", "uid-writer")
	api.addUser("pauthor", "nodeB", "uid-pauthor")
	api.authorSid, api.authorUID = "author-session", "uid-author"
	api.sessions["author-session"] = "uid-author"
	api.sessions["sid-writer"] = "uid-writer"
	api.tweets["parent"] = map[string]any{"mid": "parent", "authorId": "pauthor"}
	api.reply = map[string]any{"success": true, "mid": "c1", "commentId": "c1", "count": int64(1)}

	ret, err := entryAddComment(commentCtx(api, "add_comment", map[string]string{
		"usersid":       "sid-writer",
		"tweetid":       "parent",
		"tweetauthorid": "pauthor",
		"requestid":     "cmt-7",
		"comment":       `{"authorId":"writer","content":"hi"}`,
	}))
	if err != nil {
		t.Fatalf("add_comment returned error: %v", err)
	}
	if ok, msg := replyMessage(t, ret); !ok {
		t.Fatalf("add_comment failed: %s", msg)
	}
	if api.remote.req["requestid"] != "cmt-7" {
		t.Fatalf("requestid not forwarded: %#v", api.remote.req)
	}

	// On the peer side the requestid becomes the comment's creation mark.
	api.node = "nodeB"
	api.createErr = errors.New("stop after creation")
	api.codes["code-node"] = map[string]string{"nodeid": "nodeA", "forapp": "aid-test"}
	_, err = entryApplyComment(commentCtx(api, "apply_comment", map[string]string{
		"tweetid":       "parent",
		"tweetauthorid": "pauthor",
		"userid":        "writer",
		"nodeappcode":   "code-node",
		"requestid":     "cmt-7",
		"comment":       `{"authorId":"writer","content":"hi"}`,
	}))
	if err != nil {
		t.Fatalf("apply_comment returned error: %v", err)
	}
	if !hasCall(api, "create:comment:writer:cmt-7") {
		t.Fatalf("requestid not used as the comment mark, calls: %v", api.calls)
	}
}

// The local-delegation branch: sid must resolve to the uid the node injected
// as the app record's author. A client cannot forge that key, and a session
// that is not the app author's does not pass.
func TestApplyCommentLocalSessionMustMatchAuthorKey(t *testing.T) {
	api := newCommentAPI("nodeB")
	api.addUser("pauthor", "nodeB", "uid-pauthor")
	api.addUser("writer", "nodeA", "uid-writer")
	api.authorSid, api.authorUID = "author-session", "uid-author"
	api.sessions["author-session"] = "uid-author"
	api.sessions["sid-guest"] = "uid-guest"
	api.tweets["parent"] = map[string]any{"mid": "parent", "authorId": "pauthor"}
	api.createErr = errors.New("stop after the guard")

	base := func(sid, author string) map[string]string {
		return map[string]string{
			"sid":           sid,
			"author":        author,
			"tweetid":       "parent",
			"tweetauthorid": "pauthor",
			"comment":       `{"authorId":"writer","content":"hi"}`,
		}
	}

	for name, params := range map[string]map[string]string{
		"no author key":  base("author-session", ""),
		"foreign author": base("author-session", "uid-guest"),
		"user session":   base("sid-guest", "uid-author"),
	} {
		ret, err := entryApplyComment(commentCtx(api, "apply_comment", params))
		if err != nil {
			t.Fatalf("%s: returned error: %v", name, err)
		}
		if ok, msg := replyMessage(t, ret); ok || msg != "Not called from a peer node" {
			t.Fatalf("%s: reply %s / %s, want peer refusal", name, fmt.Sprint(ok), msg)
		}
	}

	// The matching pair passes the guard and proceeds to creation, which this
	// fixture refuses.
	ret, err := entryApplyComment(commentCtx(api, "apply_comment", base("author-session", "uid-author")))
	if err != nil {
		t.Fatalf("returned error: %v", err)
	}
	if ok, msg := replyMessage(t, ret); ok || !strings.Contains(msg, "stop after the guard") {
		t.Fatalf("reply %s / %s, want the guard passed and creation failed", fmt.Sprint(ok), msg)
	}
}

// remove_comment admits the delegating node named by the injected code: the
// deleter's own root. A code naming any other node is refused before the
// comment is touched.
func TestRemoveCommentCrossNodeNodeAppCode(t *testing.T) {
	api := newCommentAPI("nodeB")
	api.addUser("pauthor", "nodeB", "uid-pauthor")
	api.addUser("writer", "nodeA", "uid-writer")
	api.authorSid, api.authorUID = "author-session", "uid-author"
	api.sessions["author-session"] = "uid-author"
	api.tweets["parent"] = map[string]any{"mid": "parent", "authorId": "pauthor"}
	api.tweets["c1"] = map[string]any{"mid": "c1", "authorId": "writer"}
	api.list("parent", tweetCommentList, "c1")
	api.codes = map[string]map[string]string{
		"code-node":  {"nodeid": "nodeA", "forapp": "aid-test"},
		"code-wrong": {"nodeid": "nodeZ", "forapp": "aid-test"},
	}

	req := func(code string) map[string]string {
		return map[string]string{
			"tweetid":     "parent",
			"commentid":   "c1",
			"appuserid":   "writer",
			"nodeappcode": code,
		}
	}

	ret, err := entryRemoveComment(commentCtx(api, "remove_comment", req("code-node")))
	if err != nil {
		t.Fatalf("returned error: %v", err)
	}
	if ok, msg := replyMessage(t, ret); !ok {
		t.Fatalf("delegated deletion failed: %s", msg)
	}
	if !hasCall(api, "delvers:c1") || !hasCall(api, "delref:parent:c1") {
		t.Fatalf("deletion missing steps, calls: %v", api.calls)
	}

	api.calls = nil
	ret, _ = entryRemoveComment(commentCtx(api, "remove_comment", req("code-wrong")))
	if ok, msg := replyMessage(t, ret); ok || msg != "Not called from a peer node" {
		t.Fatalf("foreign node: reply %s / %s, want peer refusal", fmt.Sprint(ok), msg)
	}
	if len(api.calls) != 0 {
		t.Fatalf("refused deletion still wrote: %v", api.calls)
	}
}

// delete_comment runs on the deleter's root and delegates the parent-side
// removal to the parent author's node; a refusal there reaches the client
// unchanged and leaves the deleter's saved lists alone.
func TestDeleteCommentDelegatesFromDeletersRoot(t *testing.T) {
	api := newCommentAPI("nodeA")
	api.addUser("writer", "nodeA", "uid-writer")
	api.addUser("pauthor", "nodeB", "uid-pauthor")
	api.authorSid, api.authorUID = "author-session", "uid-author"
	api.sessions["author-session"] = "uid-author"
	api.sessions["sid-writer"] = "uid-writer"
	api.tweets["parent"] = map[string]any{"mid": "parent", "authorId": "pauthor"}

	req := func() map[string]string {
		return map[string]string{
			"usersid":   "sid-writer",
			"appuserid": "writer",
			"tweetid":   "parent",
			"commentid": "c1",
		}
	}

	api.reply = map[string]any{"success": true, "commentId": "c1", "count": int64(0)}
	ret, err := entryDeleteComment(commentCtx(api, "delete_comment", req()))
	if err != nil {
		t.Fatalf("delete_comment returned error: %v", err)
	}
	if ok, msg := replyMessage(t, ret); !ok {
		t.Fatalf("delete_comment failed: %s", msg)
	}
	if api.remote == nil || api.remote.entry != "remove_comment" {
		t.Fatalf("no delegation to remove_comment: %#v", api.remote)
	}
	if api.remote.req["appuserid"] != "writer" || api.remote.req["sid"] != "author-session" {
		t.Fatalf("delegation params wrong: %#v", api.remote.req)
	}
	// The deleted comment left the deleter's saved lists on the deleter's node.
	for _, want := range []string{"open:writer/" + userBookmarkList + "/c1", "open:writer/" + userFavoriteList + "/c1"} {
		found := false
		for _, hdel := range api.hdels {
			if hdel == want {
				found = true
			}
		}
		if !found {
			t.Fatalf("saved list %s not cleaned, hdels: %v", want, api.hdels)
		}
	}

	api.hdels = nil
	api.reply = map[string]any{"success": false, "message": "Only the comment's author, the parent's author or admin may delete this comment"}
	ret, _ = entryDeleteComment(commentCtx(api, "delete_comment", req()))
	if ok, msg := replyMessage(t, ret); ok || !strings.Contains(msg, "may delete this comment") {
		t.Fatalf("refused deletion: reply %s / %s, want the peer's refusal", fmt.Sprint(ok), msg)
	}
	if len(api.hdels) != 0 {
		t.Fatalf("refused deletion still touched saved lists: %v", api.hdels)
	}
}

// Admin's authority over every comment rests on admin's own root, so a
// delete_comment naming admin needs admin's verified session even where
// the rest of the request is in order.
func TestDeleteCommentAsAdminRequiresAdminSession(t *testing.T) {
	api := newCommentAPI("nodeA")
	api.addUser("admin", "nodeA", "uid-admin")
	api.users["admin"]["username"] = adminUsername
	api.addUser("pauthor", "nodeB", "uid-pauthor")
	api.authorSid, api.authorUID = "author-session", "uid-author"
	api.sessions["author-session"] = "uid-author"
	api.sessions["sid-admin"] = "uid-admin"
	api.tweets["parent"] = map[string]any{"mid": "parent", "authorId": "pauthor"}
	api.reply = map[string]any{"success": true, "commentId": "c1", "count": int64(0)}

	req := map[string]string{"appuserid": "admin", "tweetid": "parent", "commentid": "c1"}
	ret, _ := entryDeleteComment(commentCtx(api, "delete_comment", req))
	if ok, _ := replyMessage(t, ret); ok || api.remote != nil {
		t.Fatalf("admin deletion without a session was accepted: remote %#v", api.remote)
	}

	req["usersid"] = "sid-admin"
	ret, _ = entryDeleteComment(commentCtx(api, "delete_comment", req))
	if ok, msg := replyMessage(t, ret); !ok {
		t.Fatalf("admin deletion with a session failed: %s", msg)
	}
	if api.remote == nil || api.remote.entry != "remove_comment" || api.remote.req["appuserid"] != "admin" {
		t.Fatalf("admin deletion not delegated: %#v", api.remote)
	}
}

// When the deleter's node is the parent author's, the whole deletion happens
// locally with no cross-node call.
func TestDeleteCommentByParentAuthorRunsLocally(t *testing.T) {
	api := newCommentAPI("nodeB")
	api.addUser("pauthor", "nodeB", "uid-pauthor")
	api.addUser("writer", "nodeA", "uid-writer")
	api.authorSid, api.authorUID = "author-session", "uid-author"
	api.sessions["author-session"] = "uid-author"
	api.sessions["sid-pauthor"] = "uid-pauthor"
	api.tweets["parent"] = map[string]any{"mid": "parent", "authorId": "pauthor"}
	api.tweets["c1"] = map[string]any{"mid": "c1", "authorId": "writer"}
	api.list("parent", tweetCommentList, "c1")

	ret, err := entryDeleteComment(commentCtx(api, "delete_comment", map[string]string{
		"usersid":   "sid-pauthor",
		"appuserid": "pauthor",
		"tweetid":   "parent",
		"commentid": "c1",
	}))
	if err != nil {
		t.Fatalf("delete_comment returned error: %v", err)
	}
	if ok, msg := replyMessage(t, ret); !ok {
		t.Fatalf("delete_comment failed: %s", msg)
	}
	if api.remote != nil {
		t.Fatalf("local deletion made a cross-node call: %#v", api.remote)
	}
	if !hasCall(api, "delvers:c1") || !hasCall(api, "delref:parent:c1") {
		t.Fatalf("local deletion missing steps, calls: %v", api.calls)
	}
	found := false
	for _, hdel := range api.hdels {
		if hdel == "open:pauthor/"+userBookmarkList+"/c1" {
			found = true
		}
	}
	if !found {
		t.Fatalf("parent author's saved list not cleaned, hdels: %v", api.hdels)
	}
}

// The parent's author has authority over their own thread and nothing else: an
// object that is not one of the parent's comments is not deleted, whoever
// asks. Without the membership check the author of any tweet on a node could
// name another user's tweet as a "comment" of theirs and have it destroyed.
func TestRemoveCommentRefusesObjectsOutsideTheParent(t *testing.T) {
	api := newCommentAPI("nodeB")
	api.addUser("pauthor", "nodeB", "uid-pauthor")
	api.addUser("victim", "nodeB", "uid-victim")
	api.authorSid, api.authorUID = "author-session", "uid-author"
	api.sessions["author-session"] = "uid-author"
	api.sessions["sid-pauthor"] = "uid-pauthor"
	api.tweets["parent"] = map[string]any{"mid": "parent", "authorId": "pauthor"}
	api.tweets["victims-tweet"] = map[string]any{"mid": "victims-tweet", "authorId": "victim"}

	ret, err := entryDeleteComment(commentCtx(api, "delete_comment", map[string]string{
		"appuserid": "pauthor",
		"tweetid":   "parent",
		"commentid": "victims-tweet",
		reqUserSid:  "sid-pauthor",
	}))
	if err != nil {
		t.Fatalf("delete_comment returned error: %v", err)
	}
	if ok, msg := replyMessage(t, ret); ok || msg != "Comment not found" {
		t.Fatalf("foreign object: reply %s / %s, want Comment not found", fmt.Sprint(ok), msg)
	}
	for _, forbidden := range []string{"delvers:", "delref:", "zrem:"} {
		if hasCall(api, forbidden) {
			t.Fatalf("foreign object was touched (%s), calls: %v", forbidden, api.calls)
		}
	}
}

// A repeated named submission must not add its references a second time:
// Leither counts them, and a second count would outlive the deletion. A first
// attempt adds both; a repeat that finds the tweet committed and listed by its
// author adds neither.
func TestAddTweetRetryDoesNotRepeatReferences(t *testing.T) {
	api := newCommentAPI("nodeA")
	api.addUser("author", "nodeA", "uid-author")
	api.authorSid, api.authorUID = "author-session", "uid-author"
	api.sessions["sid-writer"] = "uid-author"
	tweetID := "mid-" + fileExtPrefix + "tweet-tweet:author:req-1"

	submit := func(payload string) (bool, string) {
		ret, err := entryAddTweet(commentCtx(api, "add_tweet", map[string]string{
			"requestid": "req-1",
			"tweet":     payload,
			reqUserSid:  "sid-writer",
		}))
		if err != nil {
			t.Fatalf("add_tweet returned error: %v", err)
		}
		return replyMessage(t, ret)
	}

	payload := map[string]any{
		"authorId": "author", "content": "hello",
		"attachments": []any{map[string]any{"mid": "media-1", "previewMid": "media-1-preview"}},
	}
	if ok, msg := submit(jsonStringify(payload)); !ok {
		t.Fatalf("initial add_tweet failed: %s", msg)
	}
	first := filterCalls(api, "addref:")
	if len(first) != 3 {
		t.Fatalf("first attempt should reference the attachment, its preview and the tweet, got %v", first)
	}

	// What the first attempt left committed.
	api.committed[tweetID] = true
	api.tweets[tweetID] = fileCoreRecord(tweetContentKey, payload)
	api.tweets[tweetID]["mid"] = tweetID
	api.tweets[tweetID]["timestamp"] = int64(1)
	payload["timestamp"] = int64(2)
	payload["favoriteCount"] = int64(3)
	api.calls = nil
	if ok, msg := submit(jsonStringify(payload)); !ok {
		t.Fatalf("matching retry failed: %s", msg)
	}
	for _, prefix := range []string{"addref:", "zadd:", "commit:", "backup:"} {
		if writes := filterCalls(api, prefix); len(writes) != 0 {
			t.Fatalf("matching retry rewrote committed state: %v", writes)
		}
	}

	api.calls = nil
	payload["attachments"] = []any{map[string]any{"mid": "media-2"}}
	if ok, msg := submit(jsonStringify(payload)); ok || msg != submissionConflict {
		t.Fatalf("changed retry: success=%t message=%q", ok, msg)
	}
	for _, prefix := range []string{"addref:", "zadd:", "commit:", "backup:"} {
		if writes := filterCalls(api, prefix); len(writes) != 0 {
			t.Fatalf("conflicting retry mutated stored state: %v", writes)
		}
	}
}

// One user's requestid never resolves to another user's object, nor a
// comment's to a tweet's: the mark carries the kind and the author.
func TestSubmissionMarkIsNamespaced(t *testing.T) {
	tweet := submissionMark("tweet", "alice", "r1")
	if tweet == submissionMark("tweet", "bob", "r1") {
		t.Fatalf("two authors share a mark: %s", tweet)
	}
	if tweet == submissionMark("comment", "alice", "r1") {
		t.Fatalf("a tweet and a comment share a mark: %s", tweet)
	}
	if submissionMark("tweet", "alice", "") != "{{auto}}" {
		t.Fatalf("no requestid must ask for a fresh id")
	}
}
