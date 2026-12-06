package briefops

import (
	"encoding/json"
	"runtime"
	"strings"
	"testing"
)

func testIdentity(value int64) *FileIdentityNumber {
	identity := FileIdentityNumber(value)
	return &identity
}

func TestFreshFileRequiresSafeAcceptedIdentity(t *testing.T) {
	req := textRequest()
	req.Kind, req.Text = "file", ""
	req.File = &File{Path: protocolTestPath("/owned/file"), SHA256: strings.Repeat("a", 64), Size: 4, Name: "a.txt", MIME: "text/plain", Presentation: "document"}
	if err := req.Validate(); err == nil {
		t.Fatal("fresh file without accepted identity was allowed")
	}
	cases := []string{
		"{\"expectedDevice\":-1,\"expectedInode\":1}",
		"{\"expectedDevice\":1.5,\"expectedInode\":1}",
		"{\"expectedDevice\":1,\"expectedInode\":0}",
		"{\"expectedDevice\":1,\"expectedInode\":18446744073709551616}",
	}
	if runtime.GOOS != "windows" {
		cases = append(cases, "{\"expectedDevice\":9007199254740992,\"expectedInode\":1}")
	}
	for _, raw := range cases {
		var identity struct {
			ExpectedDevice *FileIdentityNumber
			ExpectedInode  *FileIdentityNumber
		}
		if err := json.Unmarshal([]byte(raw), &identity); err != nil {
			// Signedness/range rejection at decoding is still rejection before dispatch.
			continue
		}
		req.File.ExpectedDevice, req.File.ExpectedInode = identity.ExpectedDevice, identity.ExpectedInode
		if err := req.Validate(); err == nil {
			t.Fatalf("unsafe identity %s accepted", raw)
		}
	}
}

func TestDigestUsesFixedCanonicalBytesAcrossAuthorizationAndUnicode(t *testing.T) {
	req := textRequest()
	got, err := req.Digest()
	if err != nil {
		t.Fatal(err)
	}
	const want = "b77111e8ba387e5def998d4c20db16ca1efd130bf8d8f63833152f6ed5a7ce08"
	if got != want {
		t.Fatalf("digest = %s, want %s", got, want)
	}
	req.AuthorizationID = "another-dispatch-grant"
	again, err := req.Digest()
	if err != nil {
		t.Fatal(err)
	}
	if again != want {
		t.Fatalf("authorization changed payload digest: %s", again)
	}
}

func TestSuppliedDigestMustMatchImmutablePayload(t *testing.T) {
	req := textRequest()
	req.RequestDigest = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	if err := req.Validate(); err == nil {
		t.Fatal("mismatched client digest accepted")
	}
	req.RequestDigest = "b77111e8ba387e5def998d4c20db16ca1efd130bf8d8f63833152f6ed5a7ce08"
	if err := req.Validate(); err != nil {
		t.Fatal(err)
	}
}

func TestDigestCanonicalizesNewlineHTMLAndOmittedFields(t *testing.T) {
	req := textRequest()
	req.Text = "A\n<&>"
	got, err := req.Digest()
	if err != nil {
		t.Fatal(err)
	}
	const want = "f338fc482e941d5fe92f83fca8b388f05ba7c3ae8ff09388af9ffc262f5f3451"
	if got != want {
		t.Fatalf("digest = %s, want %s", got, want)
	}
}

func TestFileIdentityCanonicalDigestMatchesBrief(t *testing.T) {
	req := textRequest()
	req.OperationID = "file-identity"
	req.Kind, req.Text = "file", ""
	req.File = &File{Path: "/tmp/owned.txt", SHA256: "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", Size: 4, Name: "owned.txt", MIME: "text/plain", Presentation: "document", ExpectedDevice: testIdentity(42), ExpectedInode: testIdentity(84)}
	got, err := req.Digest()
	if err != nil {
		t.Fatal(err)
	}
	const want = "e981aea669487bd229bcdcd12fcb13e5c69d10859a177684ea31028ae42189bb"
	if got != want {
		t.Fatalf("file identity digest = %s, want %s", got, want)
	}
	req.File.ExpectedInode = testIdentity(85)
	changed, err := req.Digest()
	if err != nil {
		t.Fatal(err)
	}
	if changed == want {
		t.Fatal("inode change did not change digest")
	}
	req.File.ExpectedDevice, req.File.ExpectedInode = nil, nil
	legacy, err := req.Digest()
	if err != nil {
		t.Fatal(err)
	}
	if legacy != "5d97b4ff80749541490412e9e4567c704723272402a6d66095a8b718c0d2a761" {
		t.Fatalf("legacy file digest changed: %s", legacy)
	}
	// Canonical bytes above remain the original cross-platform golden; native shape uses a native absolute path.
	req.File.Path = protocolTestPath(req.File.Path)
	if err := req.ValidateReplay(); err != nil {
		t.Fatalf("legacy replay rejected: %v", err)
	}
	if err := req.Validate(); err == nil {
		t.Fatal("fresh legacy file allowed")
	}
}

func TestProtocolRejectsUnsupportedFileAndGroupFieldsBeforeDispatch(t *testing.T) {
	file := textRequest()
	file.Kind, file.Text = "file", ""
	file.File = &File{Path: protocolTestPath("/owned/file"), SHA256: "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", Size: 4, Name: "a.txt", MIME: "text/plain", Presentation: "unknown"}
	if err := file.Validate(); err == nil {
		t.Fatal("unknown file presentation accepted")
	}
	group := textRequest()
	group.Kind, group.Text, group.TargetJID = "create-group", "", ""
	group.Group = &Group{Name: "Planning", Members: []string{"1@s.whatsapp.net"}}
	group.Mentions = []string{"2@s.whatsapp.net"}
	if err := group.Validate(); err == nil {
		t.Fatal("group mentions accepted")
	}
}
