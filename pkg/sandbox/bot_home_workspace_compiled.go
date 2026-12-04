package sandbox

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/SAP/astonish/pkg/store"
)

type BotKnowledgeRotationHome interface {
	CheckBotKnowledgeRotation(context.Context, *BotHomeBinding) error
}

const BotKnowledgeRotationProtocol = "bot_knowledge_rotation_v1"
const workspaceKnowledgeCapabilities = "knowledge-capabilities"

const workspaceScript = "script"

// Reserved private helper response: only this exact code certifies stale CAS.
const BotKnowledgeWorkspaceStaleCASCode = "bot_knowledge_stale_cas_v1"

func DecodeBotKnowledgeWorkspaceError(raw []byte) error {
	var response struct {
		Code string `json:"error_code"`
	}
	if json.Unmarshal(raw, &response) == nil {
		switch response.Code {
		case BotKnowledgeWorkspaceStaleCASCode:
			return store.ErrBotKnowledgeStaleCAS
		case "bot_knowledge_quota_v1":
			return store.ErrBotKnowledgeQuota
		}
	}
	return nil
}

// ValidateLegacyWorkspaceSnapshot accepts both the historical Go validator's
// digest and Python's ensure_ascii=True physical-inventory digest. File bytes,
// inventory and quota checks remain identical for either representation.
func ValidateLegacyWorkspaceSnapshot(s *BotHomeWorkspaceSnapshot) error {
	if err := ValidateBotHomeWorkspaceSnapshot(s); err == nil || s == nil || len(s.Files) > 4096 || len(s.Files) != len(s.Receipt.Entries) {
		return err
	}
	rows := make([]map[string]any, 0, len(s.Receipt.Entries))
	for _, e := range s.Receipt.Entries {
		rows = append(rows, map[string]any{"path": e.Path, "size_bytes": e.SizeBytes, "digest": e.Digest, "executable": e.Executable})
	}
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(rows); err != nil {
		return err
	}
	raw := bytes.TrimSuffix(buf.Bytes(), []byte("\n"))
	var ascii strings.Builder
	for _, r := range string(raw) {
		if r < 128 {
			ascii.WriteRune(r)
		} else if r <= 0xffff {
			fmt.Fprintf(&ascii, `\u%04x`, r)
		} else {
			r -= 0x10000
			fmt.Fprintf(&ascii, `\u%04x\u%04x`, 0xd800+(r>>10), 0xdc00+(r&0x3ff))
		}
	}
	sum := sha256.Sum256([]byte(ascii.String()))
	if hex.EncodeToString(sum[:]) != s.Receipt.Digest {
		return ValidateBotHomeWorkspaceSnapshot(s)
	}
	normalized := *s
	raw, _ = json.Marshal(rows)
	sum = sha256.Sum256(raw)
	normalized.Receipt.Digest = hex.EncodeToString(sum[:])
	return ValidateBotHomeWorkspaceSnapshot(&normalized)
}

const (
	workspaceKnowledgeSnapshot = "knowledge-snapshot"
	workspaceKnowledgePublish  = "knowledge-publish"
	workspaceKnowledgeVerify   = "knowledge-verify"
)

// IsCompiledWorkspaceOperation selects fixed compiled storage dispatch. Script
// storage is compiled too; only its separate untrusted scratch workload remains
// interpreted. An execution error never falls back to legacy Python storage.
func IsCompiledWorkspaceOperation(value any) bool {
	op, ok := value.(string)
	if !ok {
		return false
	}
	switch op {
	case "publish", "resolve", "read", "write", "snapshot", "list", workspaceKnowledgeSnapshot, workspaceKnowledgeCapabilities, workspaceKnowledgePublish, workspaceKnowledgeVerify, "restore", workspaceScript:
		return true
	default:
		return false
	}
}
