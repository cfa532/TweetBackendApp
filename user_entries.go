// user_entries.go — account creation, authentication and profile reads.
//
// A user account is a Mimei object whose id is derived from the username, so
// the same name always maps to the same id on every node and a name can be
// claimed exactly once. New accounts use File storage; existing accounts keep
// their format. The storage adapter exposes the account under ownerDataKey,
// alongside the user's tweet list, social graph and engagement lists.
//
// Accounts are owned by one node. user.hostIds[0] names it, and every write to
// the account belongs there; choosing that node is the client's job and
// requireRootNode in routing.go refuses a write that arrived anywhere else.
//
// Two entries here are outside that rule by necessity. register creates the
// account, so there is no root node to consult yet — the node handling the
// request becomes it. login authenticates with reads, which any node holding a
// copy can serve, because a client cannot know the root node until this reply
// tells it; only the lastLogin write that follows is confined to the root.
package lapp

import (
	"fmt"
	"strings"
)

// maxUsernameLen bounds a username, which also bounds the id derived from it.
const maxUsernameLen = 20

// validUsername reports whether a name is made only of characters that are safe
// in an id and in a URL: letters, digits, underscore and hyphen.
func validUsername(name string) bool {
	if name == "" || len(name) > maxUsernameLen {
		return false
	}
	for _, r := range name {
		switch {
		case r >= 'a' && r <= 'z',
			r >= 'A' && r <= 'Z',
			r >= '0' && r <= '9',
			r == '_', r == '-':
		default:
			return false
		}
	}
	return true
}

// Check both deterministic identities before selecting storage. Only an actual
// committed version or an announced provider claims a name; failed discovery
// must not create an account with a second identity.
func (c *ctx) identityExists(auth, mid string) (bool, error) {
	exists, err := c.hasCommittedVersion(auth, mid)
	if err != nil || exists {
		return exists, err
	}
	providers, err := c.providerAddresses(mid)
	if err != nil {
		return false, err
	}
	return len(providers) > 0, nil
}

func (c *ctx) resolveUserName(auth, username string) (string, bool, error) {
	legacy, err := c.createDatabase(auth, username)
	if err != nil {
		return "", false, err
	}
	current, err := c.fileObjectID(auth, "user", username)
	if err != nil {
		return "", false, err
	}
	oldExists, err := c.identityExists(auth, legacy)
	if err != nil {
		return "", false, err
	}
	newExists, err := c.identityExists(auth, current)
	if err != nil {
		return "", false, err
	}
	if oldExists && newExists {
		return "", false, fmt.Errorf("Conflicting account identities for username %s", username)
	}
	// Keep an existing Database account; unclaimed names use File storage.
	if oldExists {
		return legacy, true, nil
	}
	return current, newExists, nil
}

func (c *ctx) userIDForName(auth, username string) (string, error) {
	mid, _, err := c.resolveUserName(auth, username)
	return mid, err
}

// cleanHostIDs drops empty and blank entries from a hostIds array.
func cleanHostIDs(ids []string) []string {
	out := make([]string, 0, len(ids))
	for _, id := range ids {
		if strings.TrimSpace(id) != "" {
			out = append(out, id)
		}
	}
	return out
}

// ---------------------------------------------------------------------------
// register
// ---------------------------------------------------------------------------

// entryRegister creates an account.
//
// The account is created on the node handling the request; clients pick their
// home node and call it directly. The derived id is checked for an existing
// provider before anything is written — that check is what makes usernames
// unique across the network.
func entryRegister(c *ctx) (any, error) {
	// register predates the version parameter and treats its absence as v2.
	enveloped := c.version() == "" || c.isV2()
	fail := func(err error) any {
		c.failf(err)
		if enveloped {
			return respErr(err)
		}
		return map[string]any{"status": "failure", "reason": err.Error()}
	}

	if c.appID() == "" {
		return fail(fmt.Errorf("Missing application ID")), nil
	}
	if !c.has("user") {
		return fail(fmt.Errorf("Missing user data")), nil
	}
	raw, err := c.obj("user")
	if err != nil {
		c.errorf("Invalid user JSON: %s", redactParam("user", c.str("user")))
		return fail(fmt.Errorf("Invalid user data format")), nil
	}
	user := userObj(raw)

	if !validUsername(user.username()) {
		return fail(fmt.Errorf("Invalid username format")), nil
	}
	if user.username() == adminUsername {
		return fail(fmt.Errorf("This username is reserved")), nil
	}
	delete(user, "adminTweetAccessRevoked")
	// Set by this node and by admin, never by the client.
	delete(user, "locked")
	delete(user, "lockedAt")
	delete(user, "registeredOn")
	// Registering is how a guest gets an account; an owner's is created when
	// their device is paired (see sessionLogin).
	config, err := c.loadNodeConfig()
	if err != nil {
		return fail(err), nil
	}
	if !config.allowGuests {
		return fail(fmt.Errorf("This node does not accept new registrations")), nil
	}
	user["hostIds"] = strSlice(cleanHostIDs(user.hostIDs()))

	c.debugf("nodeId=%s, user=%s", c.nodeID(), redactParam("user", c.str("user")))

	// The account is created here. Clients pick the node they want to register
	// on and call it directly, so a request that arrives here is meant for here.
	authSid, err := c.authSid()
	if err != nil {
		return fail(err), nil
	}
	userMid, exists, err := c.resolveUserName(authSid, user.username())
	if err != nil {
		c.errorf("Failed to create user MID for %s: %v", user.username(), err)
		return fail(fmt.Errorf("Failed to create user account")), nil
	}

	if exists {
		return fail(fmt.Errorf("Username is taken")), nil
	}

	// A device that belonged to a locked account may not register again. The
	// fingerprint is recorded on this node before the account exists, so every
	// account registered with a device can have that device banned.
	deviceID := c.str("deviceid")
	if deviceID == "" && deviceIDRequired() {
		return fail(fmt.Errorf("Missing device ID")), nil
	}
	if len(deviceID) > maxDeviceIDLen {
		return fail(fmt.Errorf("Invalid device ID")), nil
	}
	if deviceID != "" {
		fingerprint, err := c.deviceFingerprint(authSid, deviceID)
		if err != nil {
			return fail(err), nil
		}
		banned, err := c.isDeviceBanned(authSid, fingerprint)
		if err != nil {
			return fail(err), nil
		}
		if banned {
			c.infof("registration of %s refused: device banned", user.username())
			return fail(fmt.Errorf("This device cannot register a new account")), nil
		}
		if err := c.recordDeviceRegistration(authSid, userMid, fingerprint); err != nil {
			return fail(err), nil
		}
		user["registeredOn"] = c.nodeID()
	}

	// The caller's Leither session, when there is one, becomes the identity
	// that controls the account, and Leither keeps the username and password.
	// Without one the account is created the old way, for clients that do not
	// sign in to Leither yet: a content-addressed Mimei id derived from the
	// password is stored, and login re-derives that id to compare.
	callerUID, err := c.callerUID()
	if err != nil {
		return fail(err), nil
	}
	if callerUID != "" {
		user["authUid"] = callerUID
		delete(user, "password")
	} else {
		hashed, err := c.contentID(authSid, user.password())
		if err != nil {
			c.errorf("Failed to hash password for user %s: %v", user.username(), err)
			return fail(fmt.Errorf("Failed to process password")), nil
		}
		user["password"] = hashed
	}
	user["name"] = strings.TrimSpace(user.name())
	user["profile"] = strings.TrimSpace(user.profile())

	if err := c.createAccount(authSid, userMid, user); err != nil {
		return fail(err), nil
	}

	c.debugf("User registered %s", jsonStringify(map[string]any(user)))
	user.stripPassword()
	// The account is returned as a JSON string, which is the shape the clients
	// parse.
	return c.registerReply(enveloped, map[string]any{
		"user":   jsonStringify(map[string]any(user)),
		"status": "success",
	}), nil
}

// createAccount writes a new account and publishes it. register and the first
// sign-in of an owner both end here, so an account is the same object however
// it came to exist.
func (c *ctx) createAccount(authSid, userMid string, user userObj) error {
	user["mid"] = userMid
	user["storageFormat"] = fileSchema

	now := nowMillis()
	user["timestamp"] = now
	user["lastLogin"] = now
	user["cloudDrivePort"] = mapInt(user, "cloudDrivePort", 0)

	if hosts := cleanHostIDs(user.hostIDs()); len(hosts) == 0 {
		user["hostIds"] = strSlice([]string{c.nodeID()})
	} else {
		user["hostIds"] = strSlice(hosts)
	}

	userSid, err := c.openMimei(authSid, userMid, verCur)
	if err != nil {
		c.errorf("Failed to open user storage for %s: %v", user.username(), err)
		return fmt.Errorf("Failed to create user storage")
	}
	defer c.closeMimei(userSid)

	if err := c.setValue(userSid, ownerDataKey, map[string]any(user)); err != nil {
		c.errorf("Failed to save user data for %s: %v", user.username(), err)
		return fmt.Errorf("Failed to save user data")
	}
	if err := c.backupDelRef(authSid, userMid, ""); err != nil {
		return err
	}
	// Publishing is what lets toggle_following on another node find the account.
	if err := c.mimeiPublish(authSid, userMid); err != nil {
		c.warnf("publish %s failed: %v", userMid, err)
	}
	return nil
}

// registerReply shapes a registration result. A successful reply carries the
// account as a parsed object for enveloped callers and as the original string
// for legacy ones.
func (c *ctx) registerReply(enveloped bool, result map[string]any) any {
	if !enveloped {
		return result
	}
	if mapStr(result, "status") == "success" && has(result, "user") {
		userValue := result["user"]
		if parsed, ok := toMap(userValue); ok {
			userValue = parsed
		}
		return map[string]any{"success": true, "user": userValue}
	}
	if _, ok := result["success"]; ok {
		return result
	}
	if has(result, "status") {
		out := map[string]any{"success": mapStr(result, "status") == "success"}
		for k, v := range result {
			out[k] = v
		}
		return out
	}
	return respOK(result)
}

// ---------------------------------------------------------------------------
// login
// ---------------------------------------------------------------------------

// entryLogin authenticates a username and password.
//
// The account id is derived from the username, so no lookup table is needed;
// the password is checked by re-deriving its content id and comparing. Both are
// reads, so a client may authenticate against any node holding a copy of the
// account — it has no way to know the root node before this reply tells it. The
// lastLogin write that follows is confined to that root node.
func entryLogin(c *ctx) (any, error) {
	// A caller already signed in to Leither is identified by that session.
	if c.has(reqUserSid) {
		return c.sessionLogin()
	}
	authSid, err := c.authSid()
	if err != nil {
		return c.wrapErrStatus(err), nil
	}
	userID, user, err := c.authenticate(authSid, c.str("username"), c.str("password"))
	if err != nil {
		return c.wrapErrStatus(err), nil
	}
	if user.locked() {
		return c.wrapErrStatus(fmt.Errorf(errAccountLocked)), nil
	}

	// Authenticated from here on.
	//
	// Recording the login writes to the account, so it happens only on the
	// account's root node: writing here on a replica would publish a copy the
	// root never learns about and the next synchronisation would discard it.
	// Authentication itself is a read and succeeds on any node holding a copy,
	// which is what lets a client sign in before it knows where the account
	// lives — hostIds arrives in this very reply. On any other node the account
	// is returned with the stored lastLogin rather than a value that was never
	// saved.
	//
	// A failure while recording must not turn a valid login into a rejection,
	// so the errors below fall through to returning the account.
	c.debugf("user=%s", user.username())
	if user.hostID() == c.nodeID() {
		now := nowMillis()
		user["lastLogin"] = now

		// A creation timestamp that is absent, non-positive, in the future, or
		// more than two years before this login is not usable for ordering;
		// fall back to the login time.
		const twoYearsMillis = int64(2 * 365 * 24 * 60 * 60 * 1000)
		created := mapInt(user, "timestamp", 0)
		if created <= 0 || created > now || created < now-twoYearsMillis {
			user["timestamp"] = now
		}

		if err := c.recordLogin(authSid, userID, user); err != nil {
			c.errorf("%v, loginOK=true, user=%s", err, user.username())
		}
	} else {
		c.debugf("not the root node for %s; lastLogin not recorded here", userID)
	}

	// Default the response alias after recording login so it is not persisted.
	if user.name() == "" {
		user["name"] = user.username()
	}
	user.stripPassword()
	c.debugf("login succeeded: user=%s", jsonStringify(map[string]any(user)))
	return c.wrapStatus(map[string]any{
		"user":   map[string]any(user),
		"status": "success",
	}), nil
}

// authenticate checks a username and password against the copy of the account
// this node holds, returning the account. login and open_session share it so
// the two cannot disagree about what a valid credential is.
func (c *ctx) authenticate(authSid, username, password string) (string, userObj, error) {
	userID, err := c.userIDForName(authSid, username)
	if err != nil {
		return "", nil, err
	}

	readSid, err := c.openMimei(authSid, userID, verLast)
	if err != nil {
		return "", nil, err
	}
	stored, err := c.getObject(readSid, ownerDataKey)
	c.closeMimei(readSid)
	if err != nil {
		return "", nil, err
	}
	if stored == nil {
		c.errorf("User not found for username: %s %s", username, userID)
		return "", nil, fmt.Errorf("User not found")
	}
	user := userObj(stored)

	expected, err := c.contentID(authSid, password)
	if err != nil {
		return "", nil, err
	}
	if user.password() != expected {
		return "", nil, fmt.Errorf("Wrong password")
	}
	return userID, user, nil
}

// recordLogin persists the updated lastLogin and republishes the account.
func (c *ctx) recordLogin(authSid, userID string, user userObj) error {
	mid := user.mid()
	if mid == "" {
		mid = userID
	}
	userSid, err := c.openMimei(authSid, userID, verCur)
	if err != nil {
		return fmt.Errorf("MMOpen(%s, cur): %v", userID, err)
	}
	defer c.closeMimei(userSid)

	if err := c.setValue(userSid, ownerDataKey, map[string]any(user)); err != nil {
		return err
	}
	if err := c.backupDelRef(authSid, mid, ""); err != nil {
		return err
	}
	if err := c.mimeiPublish(authSid, mid); err != nil {
		c.warnf("publish %s failed: %v", mid, err)
	}
	return nil
}

// ---------------------------------------------------------------------------
// get_userid
// ---------------------------------------------------------------------------

// entryGetUserID returns the account id a username maps to, without requiring
// the account to exist. Clients use it to address a user before they have
// fetched their profile.
func entryGetUserID(c *ctx) (any, error) {
	authSid, err := c.authSid()
	if err != nil {
		return c.wrapErr(err), nil
	}
	userID, err := c.userIDForName(authSid, c.str("username"))
	if err != nil {
		return c.wrapErr(err), nil
	}
	return c.wrapNotNull(userID, "Failed to generate user ID"), nil
}

// ---------------------------------------------------------------------------
// get_user_core_data
// ---------------------------------------------------------------------------

// entryGetUserCoreData reads the account this node holds, with the engagement
// counts computed from its lists. It is a local read only: an absent account
// means this node has no copy, and finding one elsewhere is get_user's job.
func entryGetUserCoreData(c *ctx) (any, error) {
	userID := c.str("userid")
	var result map[string]any
	err := c.readMimei("", userID, func(mmsid string) error {
		data, err := c.userCoreData(mmsid, userID)
		result = data
		return err
	})
	if err != nil {
		return c.wrapErr(err), nil
	}
	if result == nil {
		return c.wrapNotNull(nil, "User not found"), nil
	}
	c.debugf("user=%s", jsonStringify(result))
	return c.wrapNotNull(result, "User not found"), nil
}

func (c *ctx) userCoreData(mmsid, userID string) (map[string]any, error) {
	nodeID := c.nodeID()
	stored, err := c.getObject(mmsid, ownerDataKey)
	if err != nil {
		return nil, err
	}
	if stored == nil {
		c.errorf("User %s not found on node %s", userID, nodeID)
		return nil, nil
	}
	user := userObj(stored)

	// An unset profile alias is displayed as the username in read responses.
	if user.name() == "" {
		user["name"] = user.username()
	}

	// hostIds is reported as [root node, this node] so the client knows both
	// where the account is authoritative and where this copy came from.
	root := user.hostID()
	user["hostIds"] = strSlice([]string{root, nodeID})

	counts := []struct {
		field string
		key   string
		zset  bool
	}{
		{"tweetCount", userTweetList, true},
		{"followingCount", userFollowingsList, false},
		{"followersCount", userFollowersList, false},
		{"bookmarksCount", userBookmarkList, false},
		{"favoritesCount", userFavoriteList, false},
		{"commentsCount", userCommentList, false},
	}
	for _, spec := range counts {
		var n int64
		var err error
		if spec.zset {
			n, err = c.zcard(mmsid, spec.key)
		} else {
			n, err = c.hlen(mmsid, spec.key)
		}
		if err != nil {
			return nil, err
		}
		user[spec.field] = n
	}

	user.stripPassword()
	return map[string]any(user), nil
}

// ---------------------------------------------------------------------------
// get_user
// ---------------------------------------------------------------------------

// entryGetUser reads an account, falling back to a network location when this
// node has no copy.
//
// For v3 clients the fallback is omitted: they treat an absent account as
// absent and do their own recovery through resync_user, rather than following
// an address to another node.
func entryGetUser(c *ctx) (any, error) {
	userID := c.str("userid")

	user, err := c.callEntry("get_user_core_data", map[string]string{
		reqAppID:  c.appID(),
		reqAppVer: verLast,
		"userid":  userID,
	})
	if err != nil {
		return c.wrapErrAlways(err), nil
	}
	if user != nil {
		return c.alwaysOK(user, "User not found"), nil
	}
	if c.isV3() {
		return c.alwaysOK(nil, "User not found"), nil
	}

	ip, err := c.callEntry("get_provider_ip", map[string]string{
		reqAppID:  c.appID(),
		reqAppVer: verLast,
		reqMID:    userID,
	})
	if err != nil {
		return c.wrapErrAlways(err), nil
	}
	if addr := toString(ip); addr != "" {
		c.debugf("new ip %s", addr)
		return c.alwaysOK(addr, "User not found"), nil
	}
	return c.wrapErrAlways(fmt.Errorf("No provider IP found.")), nil
}

// ---------------------------------------------------------------------------
// sync_user
// ---------------------------------------------------------------------------

// entrySyncUser pulls an account's current data from its root node onto this
// one. It is the low-level half of resync_user.
func entrySyncUser(c *ctx) (any, error) {
	migrating := c.str("migrate") == "true"
	destination := c.str("hostid")
	if migrating && (destination == "" || destination != c.nodeID()) {
		return c.wrapErr(fmt.Errorf("Migration sync must target the resolved destination node")), nil
	}
	authSid, err := c.authSid()
	if err != nil {
		return c.wrapErr(err), nil
	}
	userID := c.str(reqMID)
	if err := c.mimeiSync(authSid, userID, ""); err != nil {
		return c.wrapErr(err), nil
	}
	if migrating {
		// Keep sync and its local verification in one directly timed RPC. A
		// nested cross-node RunMApp call has no published timeout control.
		data, err := c.callEntryMap("get_user_core_data", map[string]string{
			reqAppID: c.appID(), reqAppVer: verLast, reqVersion: "v3", "userid": userID,
		})
		if err != nil {
			return c.wrapErr(err), nil
		}
		owner := userObj(data)
		hosts := owner.hostIDs()
		if owner.mid() != userID || len(hosts) < 2 || hosts[0] != destination || hosts[1] != destination {
			return c.wrapErr(fmt.Errorf("Destination has not adopted the account's new root")), nil
		}
		return c.wrap(map[string]any{"success": true, "migrationComplete": true, "user": data}), nil
	}
	return c.wrap(map[string]any{"success": true}), nil
}

// ---------------------------------------------------------------------------
// resync_user
// ---------------------------------------------------------------------------

// entryResyncUser refreshes an account from its root node and returns it.
//
// This is an explicit recovery path, not a routine read: clients attach it to
// pull-to-refresh. Synchronising a user carries that user's directly referenced
// tweets, which is why v3 can return them alongside the account; it does not
// carry those tweets' comments, so a client still loads those separately.
func entryResyncUser(c *ctx) (any, error) {
	userID := c.str("userid")
	appUserID := firstNonEmpty(c.str("appuserid"), c.str("author"), userID)

	user, err := c.loadUser(userID)
	if err != nil {
		return c.wrapErrV23(err), nil
	}
	nodeID := c.nodeID()
	if user == nil || !user.hasValidHost() {
		c.errorf("missing host for user %s", jsonStringify(map[string]any{
			"userId": userID, "nodeId": nodeID,
		}))
		return c.wrapErrV23(fmt.Errorf("User not found or missing host")), nil
	}
	rootHost := user.hostID()
	c.debugf("start userId=%s nodeId=%s hostIds=%s version=%s",
		userID, nodeID, jsonStringify(strSlice(user.hostIDs())), c.version())

	tweets := []any{}
	syncErr := ""

	// Only an access node has anything to pull. On the root node there is no
	// other copy to synchronise from.
	if rootHost != nodeID {
		c.debugf("syncing user mid userId=%s hostId=%s", userID, rootHost)
		// Explicit user refresh: force the pull now instead of waiting for
		// Leither's background replication.
		authSid, err := c.authSid()
		if err == nil {
			err = c.mimeiSync(authSid, userID, rootHost)
		}
		if syncStillRunning(err) {
			c.debugf("sync continues userId=%s hostId=%s", userID, rootHost)
		} else if err != nil {
			syncErr = err.Error()
		}
		if syncErr != "" {
			// Not fatal by itself: an earlier sync may have left a usable copy
			// here. Reading it below decides whether this matters.
			c.errorf("sync failed userId=%s hostId=%s: %s", userID, rootHost, syncErr)
		}

		if c.isV3() {
			// Collecting tweets is isolated because the account is what recovery
			// is for; failing to list its tweets must not discard an account that
			// synchronised cleanly.
			collected, err := c.collectRecentTweets(userID, appUserID)
			if err != nil {
				c.errorf("v3: tweet collection failed userId=%s: %v", userID, err)
			} else {
				tweets = collected
			}
			c.debugf("v3: tweet sync done userId=%s synced=%d", userID, len(tweets))
		}
	}

	userData, err := c.callEntry("get_user_core_data", map[string]string{
		reqAppID:  c.appID(),
		reqAppVer: verLast,
		"userid":  userID,
	})
	if err != nil {
		return c.wrapErrV23(err), nil
	}
	if userData == nil {
		c.errorf("get_user_core_data returned null userId=%s", userID)
		// With no local copy to fall back on, a sync failure is the reason there
		// is nothing to return and the only detail the caller can act on.
		if syncErr != "" {
			return c.wrapErrV23(fmt.Errorf("Failed to synchronize user from %s: %s", rootHost, syncErr)), nil
		}
		return c.wrapErrV23(fmt.Errorf("Failed to retrieve user data after synchronization")), nil
	}

	c.debugf("done userId=%s version=%s tweets=%d", userID, c.version(), len(tweets))
	if c.isV3() {
		return c.wrap(map[string]any{"user": userData, "tweets": tweets}), nil
	}
	return c.wrapNotNull(userData, "User not found"), nil
}

// collectRecentTweets reads the newest tweets now present on this node for a
// user, as they stand after synchronisation.
func (c *ctx) collectRecentTweets(userID, appUserID string) ([]any, error) {
	const recentTweetCount = 40

	var ids []string
	err := c.readMimei("", userID, func(mmsid string) error {
		pairs, err := c.zrevrange(mmsid, userTweetList, 0, recentTweetCount-1)
		if err != nil {
			return err
		}
		ids = members(pairs)
		return nil
	})
	if err != nil {
		return nil, err
	}
	c.debugf("v3: userId=%s tweetIdList.length=%d", userID, len(ids))

	tweets := []any{}
	for _, tweetID := range ids {
		if tweetID == "" {
			c.debugf("v3: skipping empty element userId=%s", userID)
			continue
		}
		tweet, err := c.callEntry("get_tweet", map[string]string{
			reqAppID:    c.appID(),
			reqAppVer:   verLast,
			"tweetid":   tweetID,
			"appuserid": appUserID,
			reqVersion:  versionV3,
		})
		if err != nil || tweet == nil {
			c.debugf("v3: tweet not local, skipping tweetId=%s userId=%s", tweetID, userID)
			continue
		}
		c.debugf("v3: tweet fetched locally tweetId=%s userId=%s", tweetID, userID)
		tweets = append(tweets, tweet)
	}
	return tweets, nil
}

// ---------------------------------------------------------------------------
// set_user_avatar
// ---------------------------------------------------------------------------

// entrySetUserAvatar records a new avatar on the account's root node.
func entrySetUserAvatar(c *ctx) (any, error) {
	userID := c.str("userid")
	avatar := c.str("avatar")

	authSid, err := c.authSid()
	if err != nil {
		return c.wrapErr(err), nil
	}
	userSid, err := c.openMimei(authSid, userID, verCur)
	if err != nil {
		return c.wrapErr(err), nil
	}
	defer c.closeMimei(userSid)

	stored, err := c.getObject(userSid, ownerDataKey)
	if err != nil {
		return c.wrapErr(err), nil
	}
	nodeID := c.nodeID()
	user := userObj(stored)
	if stored == nil || !user.hasValidHost() {
		c.errorf("missing host for user %s", jsonStringify(map[string]any{
			"userId": userID, "nodeId": nodeID,
		}))
		return c.wrapErr(fmt.Errorf("User not found or missing host")), nil
	}
	// The avatar is a field of the account, so this must be the account's root
	// node. The check reuses the object already read above rather than loading
	// it a second time.
	if err := c.requireRootNodeFor(user, userID); err != nil {
		return c.wrapErr(err), nil
	}
	if err := c.requireOwner(userID); err != nil {
		return c.wrapErr(err), nil
	}

	user["avatar"] = avatar
	mid := user.mid()
	if err := c.setValue(userSid, ownerDataKey, map[string]any(user)); err != nil {
		c.errorf("Failed to save user %s: %v", userID, err)
		return c.wrapErr(err), nil
	}
	if err := c.backupDelRef(authSid, mid, ""); err != nil {
		c.errorf("Failed to save/publish user %s: %v", userID, err)
		return c.wrapErr(err), nil
	}
	if err := c.mimeiPublish(authSid, mid); err != nil {
		c.warnf("publish %s failed: %v", mid, err)
	}
	return c.wrapNotNull(avatar, "Avatar update failed"), nil
}

// ---------------------------------------------------------------------------
// verify_agent_token
// ---------------------------------------------------------------------------

// entryVerifyAgentToken checks an agent's signed request on behalf of another
// entry, and is also callable directly so a client can test its signing before
// relying on it.
func entryVerifyAgentToken(c *ctx) (any, error) {
	if c.appID() == "" {
		return agentAuthInvalid("Missing mandatory parameter: aid").toMap(), nil
	}
	auth, err := parseAgentAuth(c.str("agentAuth"))
	if err != nil {
		return agentAuthInvalid(err.Error()).toMap(), nil
	}
	if auth == nil {
		return agentAuthInvalid("Missing required agentAuth fields").toMap(), nil
	}
	requestData := map[string]any{}
	if raw := c.str("requestData"); raw != "" {
		if parsed, err := jsonParseObject(raw); err == nil {
			requestData = parsed
		}
	}
	// This entry exists to answer whether a signature verifies, so it does not
	// accept one the node could not check — matching verify_agent_token.js.
	return c.verifyAgentAuth(auth, requestData, false).toMap(), nil
}

// firstNonEmpty returns the first non-empty argument.
func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if v != "" {
			return v
		}
	}
	return ""
}
