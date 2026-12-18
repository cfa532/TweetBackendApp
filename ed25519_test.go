package lapp

import (
	"bytes"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha512"
	"encoding/base64"
	"encoding/hex"
	"testing"
)

func TestSha512MatchesStandardLibrary(t *testing.T) {
	for n := 0; n < 300; n++ {
		msg := bytes.Repeat([]byte{byte(n)}, n)
		want := sha512.Sum512(msg)
		if got := sha512Sum(msg); !bytes.Equal(got, want[:]) {
			t.Fatalf("length %d: %x, want %x", n, got, want)
		}
	}
}

// RFC 8032 section 7.1, tests 1 to 3.
func TestEd25519RFCVectors(t *testing.T) {
	for _, v := range [][3]string{
		{"d75a980182b10ab7d54bfed3c964073a0ee172f3daa62325af021a68f707511a", "",
			"e5564300c360ac729086e2cc806e828a84877f1eb8e5d974d873e065224901555fb8821590a33bacc61e39701cf9b46bd25bf5f0595bbe24655141438e7a100b"},
		{"3d4017c3e843895a92b70aa74d1b7ebc9c982ccf2ec4968cc0cd55f12af4660c", "72",
			"92a009a9f0d4cab8720e820b5f642540a2b27b5416503f8fb3762223ebdb69da085ac1e43e15996e458f3613d0f11d8c387b2eaeb4302aeeb00d291612bb0c00"},
		{"fc51cd8e6218a1a38da47ed00230f0580816ed13ba3303ac5deb911548908025", "af82",
			"6291d657deec24024827e69c3abe01a30ce548a284743a445e3680d7db5ac3ac18ff9b538d16f290ae67f760984dc6594a7c15e9716ed28dc027beceea1ec40a"},
	} {
		pub, _ := hex.DecodeString(v[0])
		msg, _ := hex.DecodeString(v[1])
		sig, _ := hex.DecodeString(v[2])
		if !ed25519Verify(pub, msg, sig) {
			t.Errorf("vector %s rejected", v[0][:8])
		}
		if ed25519Verify(pub, append(msg, 0), sig) {
			t.Errorf("vector %s accepted a changed message", v[0][:8])
		}
	}
}

// Agrees with crypto/ed25519 on signatures it made and on altered ones.
func TestEd25519MatchesStandardLibrary(t *testing.T) {
	for i := 0; i < 20; i++ {
		pub, priv, _ := ed25519.GenerateKey(rand.Reader)
		other, _, _ := ed25519.GenerateKey(rand.Reader)
		msg := make([]byte, i*13)
		rand.Read(msg)
		sig := ed25519.Sign(priv, msg)
		flipR := append([]byte{}, sig...)
		flipR[3] ^= 1
		flipS := append([]byte{}, sig...)
		flipS[40] ^= 1
		for name, c := range map[string]struct {
			pub, msg, sig []byte
		}{
			"valid":        {pub, msg, sig},
			"other key":    {other, msg, sig},
			"changed text": {pub, append(append([]byte{}, msg...), 'x'), sig},
			"changed R":    {pub, msg, flipR},
			"changed S":    {pub, msg, flipS},
			"short":        {pub, msg, sig[:63]},
			"zero key":     {make([]byte, 32), msg, sig},
		} {
			want := ed25519.Verify(c.pub, c.msg, c.sig)
			if len(c.sig) != ed25519.SignatureSize {
				want = false
			}
			if got := ed25519Verify(c.pub, c.msg, c.sig); got != want {
				t.Fatalf("%d %s: got %t, want %t", i, name, got, want)
			}
		}
	}
}

// S at or above the group order is refused, as RFC 8032 requires: adding the
// order to S would otherwise give a second valid signature.
func TestEd25519RejectsUnreducedS(t *testing.T) {
	pub, priv, _ := ed25519.GenerateKey(rand.Reader)
	sig := ed25519.Sign(priv, []byte("hi"))
	s := leInt(sig[32:])
	s.Add(s, newEdCurve().l)
	if s.BitLen() > 256 {
		t.Skip("S + l does not fit in 32 bytes")
	}
	forged := append(append([]byte{}, sig[:32]...), leBytes(s)...)
	if ed25519Verify(pub, []byte("hi"), forged) {
		t.Fatal("accepted S + l")
	}
}

// The request the dTweet importer sends: the agent key as raw base64, and a
// signature over the sorted JSON of authorId, content, mimeiId and timestamp.
func TestAgentAuthAcceptsAnImporterSignature(t *testing.T) {
	pub, priv, _ := ed25519.GenerateKey(rand.Reader)
	api := newCommentAPI("nodeA")
	api.addUser("alice", "nodeA", "uid-a")
	api.users["alice"]["agentPublicKey"] = base64.StdEncoding.EncodeToString(pub)
	c := commentCtx(api, "add_tweet", nil)

	content := `Line "one" & <two> 中文 😀`
	ts := nowMillis()
	signed := jsonStringify(map[string]any{"authorId": "alice", "content": content, "mimeiId": "alice", "timestamp": ts})
	auth := map[string]any{"mimeiId": "alice", "timestamp": ts,
		"signature": base64.StdEncoding.EncodeToString(ed25519.Sign(priv, []byte(signed)))}

	if r := c.verifyAgentAuth(auth, map[string]any{"authorId": "alice", "content": content}); !r.valid {
		t.Fatalf("refused: %s", r.reason)
	}
	if r := c.verifyAgentAuth(auth, map[string]any{"authorId": "alice", "content": content + "!"}); r.valid {
		t.Fatal("accepted a signature over other content")
	}
}

// add_tweet and add_comment take a signature from the author's agent key in
// place of a session. Another key, other content, or the 64 zero bytes the old
// release accepted are refused.
func TestSignedPostAndCommentNeedTheAuthorsKey(t *testing.T) {
	pub, priv, _ := ed25519.GenerateKey(rand.Reader)
	_, otherPriv, _ := ed25519.GenerateKey(rand.Reader)
	sign := func(key ed25519.PrivateKey, content string) string {
		ts := nowMillis()
		msg := jsonStringify(map[string]any{"authorId": "alice", "content": content, "mimeiId": "alice", "timestamp": ts})
		return jsonStringify(map[string]any{"mimeiId": "alice", "timestamp": ts,
			"signature": base64.StdEncoding.EncodeToString(ed25519.Sign(key, []byte(msg)))})
	}
	zero := jsonStringify(map[string]any{"mimeiId": "alice", "timestamp": nowMillis(),
		"signature": base64.StdEncoding.EncodeToString(make([]byte, 64))})
	for _, tc := range []struct {
		name, auth string
		want       bool
	}{
		{"author's key", sign(priv, "hi"), true},
		{"other key", sign(otherPriv, "hi"), false},
		{"other content", sign(priv, "bye"), false},
		{"zero signature", zero, false},
	} {
		for _, entry := range []string{"add_tweet", "add_comment"} {
			api := newCommentAPI("nodeA")
			api.addUser("alice", "nodeA", "uid-a")
			api.addUser("bob", "nodeB", "uid-b")
			api.users["alice"]["agentPublicKey"] = base64.StdEncoding.EncodeToString(pub)
			api.authorSid, api.authorUID = "author-session", "uid-author"
			api.tweets["parent"] = map[string]any{"mid": "parent", "authorId": "bob"}
			api.reply = map[string]any{"success": true, "mid": "c1", "commentId": "c1", "count": int64(1)}
			params := map[string]string{"agentAuth": tc.auth, "requestid": "r1",
				"tweet": `{"authorId":"alice","content":"hi"}`, "comment": `{"authorId":"alice","content":"hi"}`,
				"tweetid": "parent", "tweetauthorid": "bob"}
			ret, err := commentCtx(api, entry, nil).callEntry(entry, params)
			if err != nil {
				t.Fatal(err)
			}
			if ok, msg := replyMessage(t, ret); ok != tc.want {
				t.Errorf("%s %s: success=%t (%s), want %t", entry, tc.name, ok, msg, tc.want)
			}
		}
	}
}
