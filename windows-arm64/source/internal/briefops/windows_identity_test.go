//go:build windows

package briefops

import (
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
)

func TestWindowsFileIdentityRangeIsExact(t *testing.T) {
	for _, inode := range []string{"9007199254740993", "9223372036854775809", "18446744073709551615"} {
		raw := "{\"expectedDevice\":4294967295,\"expectedInode\":" + inode + "}"
		var file File
		if err := json.Unmarshal([]byte(raw), &file); err != nil {
			t.Fatalf("decode exact native inode %s: %v", inode, err)
		}
		file.Path = filepath.Join(t.TempDir(), "owned.txt")
		file.SHA256 = strings.Repeat("a", 64)
		file.Size = 4
		file.Name = "owned.txt"
		file.MIME = "text/plain"
		file.Presentation = "document"
		request := Request{ProtocolVersion: 1, OperationID: "owned-operation", AuthorizationID: "owned-authorization", AccountJID: "14155552699@s.whatsapp.net", StoreBinding: "owned-binding", Kind: "file", TargetJID: "14155552671@s.whatsapp.net", File: &file}
		if err := request.Validate(); err != nil {
			t.Fatalf("validate exact native inode %s: %v", inode, err)
		}
		encoded, err := json.Marshal(file)
		if err != nil || !strings.Contains(string(encoded), "\"expectedInode\":"+inode) {
			t.Fatalf("native inode was not preserved: %s %v", encoded, err)
		}
	}
}
