// account_lock_entries.go — locking an account and banning its device.
//
// Registration records a fingerprint of the registering device. Locking an
// account stops it from signing in or writing, and adds that fingerprint to a
// ban list every node consults before it registers a new account.
//
// Three places hold the data, each chosen for who must read it:
//
//   - The device fingerprint stays on the node that registered the account, in
//     a database that is never published and that guests cannot read. Putting
//     it in the account would let anyone see which accounts share a device. The
//     account names that node in registeredOn.
//   - The locked flag is in the account, written on its root node like every
//     other change to it.
//   - The ban list is one published database with a fixed id, so every node
//     can find it. Only admin's root node writes it. Other nodes read their
//     copy, which Leither keeps current once they provide it, so a new ban
//     reaches them as fast as Leither synchronises, not at once.
//
// Locks are issued by the operator of admin's root node with
// tweet-lock-account.sh: having a shell on that machine is the authority, as
// it is for tweet-owner.sh and tweet-reset-password.sh. Its node then asks the
// account's root and the registering node through guarded peer entries, which
// check that the call comes from admin's root.
//
// The fingerprint is only as good as the device id the client sends. A client
// that invents a fresh id for every registration is not stopped by a ban.
package lapp

import (
	"fmt"
)

// errAccountLocked is returned to a locked account's sign-in and writes.
const errAccountLocked = "This account is locked"

// deviceIDRequired decides what a registration without a device id means.
// Released clients do not send one yet, so it is accepted; switch this to true
// once every client sends it. It is a function because package-level variables
// are not initialised by the node's interpreter (see main.go).
func deviceIDRequired() bool { return false }

// maxDeviceIDLen bounds the device id a client sends.
const maxDeviceIDLen = 128

// accountLockFile is the operator's lock request: {"username": ...}.
const accountLockFile = "tweet.account-lock.json"

// The marks below contain ':' so they can never equal a username, which is also
// used as a database mark (resolveUserName).
const (
	bannedDevicesMark          = "tweet:banned-devices"
	deviceRegistrationsMarkPfx = "tweet:device-registrations:"
	deviceFingerprintPrefix    = "tweet-device:"
)

// deviceFingerprint derives the stored stand-in for a device id, the same way
// passwords are stored: the id is a content id, the raw value is not kept.
func (c *ctx) deviceFingerprint(authSid, deviceID string) (string, error) {
	return c.contentID(authSid, deviceFingerprintPrefix+deviceID)
}

// deviceRegistrationsMid is this node's private record of which device
// registered which account. The node id in the mark keeps every node's record
// a separate object.
func (c *ctx) deviceRegistrationsMid(authSid string) (string, error) {
	mid, err := c.api.MMCreate(authSid, c.appID(), appExt, deviceRegistrationsMarkPfx+c.nodeID(), mimeiTypeDatabase, rightPrivate)
	if err != nil {
		return "", fmt.Errorf("MMCreate(device registrations): %v", err)
	}
	return mid, nil
}

// recordDeviceRegistration keeps userID -> fingerprint on this node. It is
// committed but never published.
func (c *ctx) recordDeviceRegistration(authSid, userID, fingerprint string) error {
	mid, err := c.deviceRegistrationsMid(authSid)
	if err != nil {
		return err
	}
	sid, err := c.openMimei(authSid, mid, verCur)
	if err != nil {
		return fmt.Errorf("MMOpen(device registrations, cur): %v", err)
	}
	defer c.closeMimei(sid)
	if err := c.setValue(sid, userID, map[string]any{"device": fingerprint, "registeredAt": nowMillis()}); err != nil {
		return err
	}
	return c.backupDelRef(authSid, mid, "")
}

// isDeviceBanned looks a fingerprint up in this node's copy of the ban list.
//
// A node without a copy fetches one and becomes a provider, so Leither keeps
// it current from then on. A list with no copy anywhere means no device has
// been banned yet. A list that exists but cannot be fetched is an error: the
// registration is refused rather than let through unchecked.
func (c *ctx) isDeviceBanned(authSid, fingerprint string) (bool, error) {
	mid, err := c.createDatabase(authSid, bannedDevicesMark)
	if err != nil {
		return false, err
	}
	local, err := c.hasCommittedVersion(authSid, mid)
	if err != nil {
		return false, err
	}
	if !local {
		providers, err := c.providerAddresses(mid)
		if err != nil {
			return false, err
		}
		if len(providers) == 0 {
			return false, nil
		}
		if err := c.mimeiSync(authSid, mid, ""); err != nil {
			return false, fmt.Errorf("Could not load the device ban list: %v", err)
		}
		c.ensureProvided(authSid, mid)
	}
	var banned bool
	err = c.readMimei(authSid, mid, func(sid string) error {
		value, err := c.getValue(sid, fingerprint)
		banned = value != nil
		return err
	})
	return banned, err
}

// banDevice adds a fingerprint to the ban list. Called only on admin's root,
// which is the list's root.
func (c *ctx) banDevice(authSid, fingerprint, userID string) error {
	mid, err := c.createDatabase(authSid, bannedDevicesMark)
	if err != nil {
		return err
	}
	sid, err := c.openMimei(authSid, mid, verCur)
	if err != nil {
		return fmt.Errorf("MMOpen(device ban list, cur): %v", err)
	}
	defer c.closeMimei(sid)
	if err := c.setValue(sid, fingerprint, map[string]any{"userid": userID, "bannedAt": nowMillis()}); err != nil {
		return err
	}
	if err := c.backupDelRef(authSid, mid, ""); err != nil {
		return err
	}
	return c.mimeiPublish(authSid, mid)
}

// ---------------------------------------------------------------------------
// lock_account — on admin's root node, from tweet-lock-account.sh
// ---------------------------------------------------------------------------

func entryLockAccount(c *ctx) (any, error) {
	username := c.str("username")
	request, err := readOperatorRequest(accountLockFile)
	if err != nil {
		return respErr(err), nil
	}
	if request == nil || !validUsername(username) || mapStr(request, "username") != username {
		return respFail("No account lock was requested for this username"), nil
	}
	if username == adminUsername {
		return respFail("The admin account cannot be locked"), nil
	}

	authSid, err := c.authSid()
	if err != nil {
		return respErr(err), nil
	}
	adminID, exists, err := c.resolveUserName(authSid, adminUsername)
	if err != nil {
		return respErr(err), nil
	}
	if !exists {
		return respFail("There is no admin account"), nil
	}
	admin, err := c.knownUser(adminID)
	if err != nil {
		return respErr(err), nil
	}
	if err := c.requireRootNodeFor(admin, adminID); err != nil {
		return respFail("Lock accounts on admin's root node " + admin.hostID()), nil
	}
	targetID, exists, err := c.resolveUserName(authSid, username)
	if err != nil {
		return respErr(err), nil
	}
	if !exists {
		return respFail("User not found"), nil
	}

	// The account is locked on its own root.
	targetRoot, err := c.userRootNode(targetID)
	if err != nil {
		return respErr(err), nil
	}
	peer := func(node, entry string) (map[string]any, error) {
		reply, err := c.callPeerEntry(authSid, node, entry, map[string]string{"userid": adminID, "targetid": targetID})
		if err != nil {
			return nil, err
		}
		response, ok := toMap(reply)
		if !ok || !mapBool(response, "success") {
			message := "no reply"
			if ok {
				message = mapStr(response, "message")
			}
			return nil, fmt.Errorf("%s on node %s: %s", entry, node, message)
		}
		return response, nil
	}
	locked, err := peer(targetRoot, "apply_account_lock")
	if err != nil {
		return respErr(err), nil
	}
	result := map[string]any{"success": true, "userid": targetID, "deviceBanned": false}

	// The device is banned with the fingerprint its registering node recorded.
	registeredOn := mapStr(locked, "registeredOn")
	if registeredOn == "" {
		result["message"] = "No device was recorded when this account registered"
		return result, nil
	}
	recorded, err := peer(registeredOn, "get_device_registration")
	if err != nil {
		result["message"] = "Could not read the account's device: " + err.Error()
		return result, nil
	}
	if err := c.banDevice(authSid, mapStr(recorded, "device"), targetID); err != nil {
		result["message"] = "Could not ban the account's device: " + err.Error()
		return result, nil
	}
	result["deviceBanned"] = true
	c.infof("account %s (%s) locked and its device banned", username, targetID)
	return result, nil
}

// requireAdminPeer admits a peer call made by admin's root node on admin's
// behalf.
func (c *ctx) requireAdminPeer(adminID string) error {
	if err := c.requirePeerCall(adminID); err != nil {
		return err
	}
	admin, err := c.knownUser(adminID)
	if err != nil {
		return err
	}
	if admin.username() != adminUsername {
		return fmt.Errorf("Only admin can lock an account")
	}
	return nil
}

// ---------------------------------------------------------------------------
// apply_account_lock — on the locked account's root node
// ---------------------------------------------------------------------------

func entryApplyAccountLock(c *ctx) (any, error) {
	adminID, targetID := c.str("userid"), c.str("targetid")
	if adminID == "" || targetID == "" || adminID == targetID {
		return respFail("Expected admin and another account"), nil
	}
	if err := c.requireAdminPeer(adminID); err != nil {
		return respErr(err), nil
	}
	authSid, err := c.authSid()
	if err != nil {
		return respErr(err), nil
	}
	target, err := c.storedUser(authSid, targetID)
	if err != nil {
		return respErr(err), nil
	}
	if err := c.requireRootNodeFor(target, targetID); err != nil {
		return respErr(err), nil
	}

	sid, err := c.openMimei(authSid, targetID, verCur)
	if err != nil {
		return respErr(err), nil
	}
	defer c.closeMimei(sid)
	stored, err := c.getObject(sid, ownerDataKey)
	if err != nil {
		return respErr(err), nil
	}
	if stored == nil {
		return respFail("User not found"), nil
	}
	stored["locked"] = true
	stored["lockedAt"] = nowMillis()
	if err := c.setValue(sid, ownerDataKey, stored); err != nil {
		return respErr(err), nil
	}
	if err := c.backupDelRef(authSid, targetID, ""); err != nil {
		return respErr(err), nil
	}
	if err := c.mimeiPublish(authSid, targetID); err != nil {
		return respErr(err), nil
	}
	return map[string]any{"success": true, "registeredOn": userObj(stored).registeredOn()}, nil
}

// ---------------------------------------------------------------------------
// get_device_registration — on the node that registered the account
// ---------------------------------------------------------------------------

func entryGetDeviceRegistration(c *ctx) (any, error) {
	adminID, targetID := c.str("userid"), c.str("targetid")
	if adminID == "" || targetID == "" {
		return respFail("Expected admin and an account"), nil
	}
	if err := c.requireAdminPeer(adminID); err != nil {
		return respErr(err), nil
	}
	authSid, err := c.authSid()
	if err != nil {
		return respErr(err), nil
	}
	mid, err := c.deviceRegistrationsMid(authSid)
	if err != nil {
		return respErr(err), nil
	}
	var record map[string]any
	err = c.readMimei(authSid, mid, func(sid string) error {
		record, err = c.getObject(sid, targetID)
		return err
	})
	if err != nil {
		return respErr(err), nil
	}
	if mapStr(record, "device") == "" {
		return respFail("No device is recorded for this account on this node"), nil
	}
	return map[string]any{"success": true, "device": mapStr(record, "device")}, nil
}
