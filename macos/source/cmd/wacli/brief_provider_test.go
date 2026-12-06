package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/openclaw/wacli/internal/briefops"
	"go.mau.fi/whatsmeow/types"
)

func TestReadBriefFileRejectsControlFilename(t *testing.T) {
	path := filepath.Join(t.TempDir(), "safe.txt")
	if err := os.WriteFile(path, []byte("data"), 0600); err != nil {
		t.Fatal(err)
	}
	h := sha256.Sum256([]byte("data"))
	_, err := readBriefFile(briefops.File{Path: path, SHA256: hex.EncodeToString(h[:]), Size: 4, Name: "bad\tname", MIME: "text/plain", Presentation: "document"})
	if err == nil {
		t.Fatal("control filename accepted")
	}
}

func TestBriefFileOpenRejectsSymlinkToSameInode(t *testing.T) {
	dir := t.TempDir()
	real := filepath.Join(dir, "real.txt")
	link := filepath.Join(dir, "staged.txt")
	if err := os.WriteFile(real, []byte("data"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(real, link); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	file, err := openBriefFileNoFollow(link)
	if err == nil {
		file.Close()
		t.Fatal("followed symlink to the same inode")
	}
	file, err = openBriefFileNoFollow(real)
	if err != nil {
		t.Fatal(err)
	}
	file.Close()
}

func TestGroupEnvelopeRetainsPartialMemberFailure(t *testing.T) {
	group := &types.GroupInfo{JID: types.NewJID("100", types.GroupServer), GroupName: types.GroupName{Name: "Planning"}, Participants: []types.GroupParticipant{{JID: types.NewJID("14155550002", types.DefaultUserServer), Error: 403}}}
	envelope, err := encodeBriefGroupEnvelope(briefops.Request{AccountJID: "14155550001@s.whatsapp.net"}, group)
	if err != nil {
		t.Fatal(err)
	}
	var decoded struct {
		JID          string `json:"jid"`
		Participants []struct {
			Error int `json:"error"`
		} `json:"participants"`
	}
	if err := json.Unmarshal(envelope, &decoded); err != nil {
		t.Fatal(err)
	}
	if decoded.JID != "100@g.us" || len(decoded.Participants) != 1 || decoded.Participants[0].Error != 403 {
		t.Fatalf("partial group result = %+v", decoded)
	}
}
