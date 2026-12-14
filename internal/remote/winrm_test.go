package remote

import (
	"bytes"
	"encoding/base64"
	"regexp"
	"strings"
	"testing"
)

var chunkPattern = regexp.MustCompile(`\$f=\[IO\.File\]::Open\('(.*?)','(Create|Append)','Write'\)`)
var b64Pattern = regexp.MustCompile(`FromBase64String\('([^']*)'\)`)

// decodeUpload replays the upload commands the way the guest would, and returns the file bytes.
func decodeUpload(t *testing.T, cmds []string) []byte {
	t.Helper()
	var file []byte
	for i, cmd := range cmds {
		if len(cmd) > 7000 {
			t.Errorf("command %d is %d bytes; too long for cmd.exe", i, len(cmd))
		}
		m := chunkPattern.FindStringSubmatch(cmd)
		if m == nil {
			t.Fatalf("command %d has no file open: %s", i, cmd)
		}
		if (i == 0) != (m[2] == "Create") {
			t.Errorf("command %d mode = %s; only the first command creates", i, m[2])
		}
		if !strings.HasPrefix(cmd, "powershell.exe ") {
			t.Errorf("command %d is not a PowerShell call", i)
		}
		if b := b64Pattern.FindStringSubmatch(cmd); b != nil {
			raw, err := base64.StdEncoding.DecodeString(b[1])
			if err != nil {
				t.Fatalf("command %d: %v", i, err)
			}
			file = append(file, raw...)
		}
	}
	return file
}

func TestUploadCommandsRoundTripLargeFile(t *testing.T) {
	data := bytes.Repeat([]byte("0123456789abcdef"), 1000) // 16000 bytes, spans several chunks
	cmds := uploadCommands(`C:\ProgramData\tpx\user-data\user-data.ps1`, data)
	if len(cmds) < 2 {
		t.Fatalf("expected several chunks, got %d", len(cmds))
	}
	if got := decodeUpload(t, cmds); !bytes.Equal(got, data) {
		t.Errorf("reassembled %d bytes, want %d", len(got), len(data))
	}
}

func TestUploadCommandsEmptyFileStillCreated(t *testing.T) {
	cmds := uploadCommands(`C:\x\empty.ps1`, nil)
	if len(cmds) != 1 || !strings.Contains(cmds[0], "'Create'") {
		t.Errorf("empty upload = %v", cmds)
	}
}

func TestUploadCommandsEscapeSingleQuotesInPath(t *testing.T) {
	cmds := uploadCommands(`C:\it's\x.ps1`, []byte("x"))
	if !strings.Contains(cmds[0], `C:\it''s\x.ps1`) {
		t.Errorf("path not escaped: %s", cmds[0])
	}
}
