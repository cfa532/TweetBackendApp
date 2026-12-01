// password_reset_entries.go — an operator resets an account's stored password.
//
// Like ownership (tweet.node.json), the authority here is access to the
// machine: the entry acts only on a request file that tweet-reset-password.sh
// writes beside the Leither executable and removes after the call. A network
// caller cannot create that file, so calling the entry from outside does
// nothing. A request left behind by an interrupted script only repeats the same
// reset for the same username.
//
// Only the account's stored password id changes here. The password Leither
// keeps for a bound account's guest identity is not the MApp's to change; the
// script sets it with "Leither user setinfo", using the authUid returned here.
package lapp

import (
	"fmt"
	"os"
)

// passwordResetFile is the operator's request: {"username": ..., "password": ...}.
const passwordResetFile = "tweet.password-reset.json"

func entryResetPassword(c *ctx) (any, error) {
	username := c.str("username")
	path := leitherRootFile(passwordResetFile)
	if path == "" {
		return respFail("No password reset was requested on this node"), nil
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return respErr(fmt.Errorf("read %s: %v", passwordResetFile, err)), nil
	}
	request, err := jsonParseObject(string(data))
	if err != nil {
		return respErr(fmt.Errorf("invalid %s: %v", passwordResetFile, err)), nil
	}
	password := mapStr(request, "password")
	if !validUsername(username) || mapStr(request, "username") != username || password == "" {
		return respFail("No password reset was requested for this username"), nil
	}

	authSid, err := c.authSid()
	if err != nil {
		return respErr(err), nil
	}
	userID, exists, err := c.resolveUserName(authSid, username)
	if err != nil {
		return respErr(err), nil
	}
	if !exists {
		return respFail("User not found"), nil
	}
	user, err := c.storedUser(authSid, userID)
	if err != nil {
		return respErr(err), nil
	}
	if err := c.requireRootNodeFor(user, userID); err != nil {
		return respErr(err), nil
	}
	hashed, err := c.contentID(authSid, password)
	if err != nil {
		return respErr(err), nil
	}

	userSid, err := c.openMimei(authSid, userID, verCur)
	if err != nil {
		return respErr(err), nil
	}
	defer c.closeMimei(userSid)
	stored, err := c.getObject(userSid, ownerDataKey)
	if err != nil {
		return respErr(err), nil
	}
	if stored == nil {
		return respFail("User not found"), nil
	}
	stored["password"] = hashed
	if err := c.setValue(userSid, ownerDataKey, stored); err != nil {
		return respErr(err), nil
	}
	if err := c.backupDelRef(authSid, userID, ""); err != nil {
		return respErr(err), nil
	}
	if err := c.mimeiPublish(authSid, userID); err != nil {
		return respErr(err), nil
	}
	c.infof("password reset by the node operator for %s (%s)", username, userID)
	return map[string]any{
		"success": true,
		"userid":  userID,
		"authUid": userObj(stored).authUID(),
	}, nil
}
