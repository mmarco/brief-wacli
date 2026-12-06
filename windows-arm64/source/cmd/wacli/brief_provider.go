package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"strings"
	"time"
	"unicode"

	"github.com/openclaw/wacli/internal/briefops"
	"github.com/openclaw/wacli/internal/wa"
	"go.mau.fi/whatsmeow"
	waProto "go.mau.fi/whatsmeow/binary/proto"
	"go.mau.fi/whatsmeow/types"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"
)

type briefNativeSender interface {
	ReserveBriefMessageID() types.MessageID
	SendBriefMessage(context.Context, types.JID, *waProto.Message, types.MessageID) (whatsmeow.SendResponse, error)
}

func (p *briefProvider) native() (briefNativeSender, error) {
	s, ok := p.wa.(briefNativeSender)
	if !ok {
		return nil, fmt.Errorf("helper native-ID send seam unavailable")
	}
	return s, nil
}

func (p *briefProvider) ReserveMessageID() string {
	s, err := p.native()
	if err != nil {
		return ""
	}
	return string(s.ReserveBriefMessageID())
}

func briefTarget(jid string) (types.JID, error) {
	parsed, err := types.ParseJID(jid)
	if err != nil || parsed.IsEmpty() || (parsed.Server != types.DefaultUserServer && parsed.Server != types.HiddenUserServer && parsed.Server != types.GroupServer) {
		return types.JID{}, fmt.Errorf("unsupported WhatsApp target")
	}
	return parsed, nil
}

func (p *briefProvider) SendText(ctx context.Context, req briefops.Request, nativeID string) ([]byte, error) {
	target, err := briefTarget(req.TargetJID)
	if err != nil {
		return nil, briefops.BeforeDispatch(err)
	}
	var replyID, replySender string
	if req.Quote != nil {
		if req.Quote.ChatJID != req.TargetJID {
			return nil, briefops.BeforeDispatch(fmt.Errorf("quote belongs to another chat"))
		}
		quoted, err := p.db.GetMessage(req.TargetJID, req.Quote.MessageID)
		if err != nil || quoted.Revoked || quoted.DeletedForMe || quoted.PayloadPurgedAt != nil || quoted.DeletedAt != nil || quoted.SenderJID != req.Quote.SenderJID {
			return nil, briefops.BeforeDispatch(fmt.Errorf("quoted message unavailable or changed"))
		}
		replyID, replySender = req.Quote.MessageID, req.Quote.SenderJID
	}
	msg, plain, err := buildTextMessageWithSelf(p.db, target, target, req.Text, replyID, replySender, p.wa.LinkedJID(), nil, req.Mentions)
	if err != nil {
		return nil, briefops.BeforeDispatch(err)
	}
	if plain {
		msg = &waProto.Message{Conversation: proto.String(req.Text)}
	}
	s, err := p.native()
	if err != nil {
		return nil, briefops.BeforeDispatch(err)
	}
	ack, err := s.SendBriefMessage(ctx, target, msg, types.MessageID(nativeID))
	if err != nil {
		return nil, err
	}
	if ack.ID != types.MessageID(nativeID) {
		return nil, fmt.Errorf("provider returned a different native message ID")
	}
	return briefAckEnvelope(req, ack, msg, "text", nil)
}

func (p *briefProvider) SendFile(ctx context.Context, req briefops.Request, nativeID string, start func([]byte) error) ([]byte, error) {
	target, err := briefTarget(req.TargetJID)
	if err != nil {
		return nil, briefops.BeforeDispatch(err)
	}
	data, err := readBriefFile(*req.File)
	if err != nil {
		return nil, briefops.BeforeDispatch(err)
	}
	mediaType, uploadType, err := resolveSendMediaType(req.File.MIME, req.File.Presentation)
	if err != nil {
		return nil, briefops.BeforeDispatch(err)
	}
	up, err := p.wa.Upload(ctx, data, uploadType)
	if err != nil {
		return nil, briefops.BeforeDispatch(err)
	}
	msg := &waProto.Message{}
	switch mediaType {
	case "image":
		img, err := newImageMessage(up, req.File.MIME, "", data)
		if err != nil {
			return nil, briefops.BeforeDispatch(err)
		}
		msg.ImageMessage = img
	case "video":
		msg.VideoMessage = &waProto.VideoMessage{URL: proto.String(up.URL), DirectPath: proto.String(up.DirectPath), MediaKey: up.MediaKey, FileEncSHA256: up.FileEncSHA256, FileSHA256: up.FileSHA256, FileLength: proto.Uint64(up.FileLength), Mimetype: proto.String(req.File.MIME)}
	case "audio":
		msg.AudioMessage = newAudioMessage(up, req.File.MIME, false, voiceNoteMetadata{})
	default:
		msg.DocumentMessage = &waProto.DocumentMessage{URL: proto.String(up.URL), DirectPath: proto.String(up.DirectPath), MediaKey: up.MediaKey, FileEncSHA256: up.FileEncSHA256, FileSHA256: up.FileSHA256, FileLength: proto.Uint64(up.FileLength), Mimetype: proto.String(req.File.MIME), FileName: proto.String(req.File.Name), Title: proto.String(req.File.Name)}
	}
	if req.Quote != nil {
		if req.Quote.ChatJID != req.TargetJID {
			return nil, briefops.BeforeDispatch(fmt.Errorf("quote belongs to another chat"))
		}
		quoted, err := p.db.GetMessage(req.TargetJID, req.Quote.MessageID)
		if err != nil || quoted.Revoked || quoted.DeletedForMe || quoted.PayloadPurgedAt != nil || quoted.DeletedAt != nil || quoted.SenderJID != req.Quote.SenderJID {
			return nil, briefops.BeforeDispatch(fmt.Errorf("quoted message unavailable or changed"))
		}
		contextInfo, err := buildReplyContextInfo(p.db, target, req.Quote.MessageID, req.Quote.SenderJID)
		if err != nil {
			return nil, briefops.BeforeDispatch(err)
		}
		attachSendFileReplyContext(msg, contextInfo)
	}
	s, err := p.native()
	if err != nil {
		return nil, briefops.BeforeDispatch(err)
	}
	fact, err := json.Marshal(map[string]any{"url": up.URL, "directPath": up.DirectPath, "mediaKey": up.MediaKey, "fileEncSHA256": up.FileEncSHA256, "fileSHA256": up.FileSHA256, "fileLength": up.FileLength, "sha256": req.File.SHA256})
	if err != nil {
		return nil, briefops.BeforeDispatch(err)
	}
	if err := start(fact); err != nil {
		return nil, briefops.BeforeDispatch(err)
	}
	ack, err := s.SendBriefMessage(ctx, target, msg, types.MessageID(nativeID))
	if err != nil {
		return nil, err
	}
	if ack.ID != types.MessageID(nativeID) {
		return nil, fmt.Errorf("provider returned a different native message ID")
	}
	return briefAckEnvelope(req, ack, msg, mediaType, map[string]any{"name": req.File.Name, "mime": req.File.MIME, "sha256": req.File.SHA256, "size": req.File.Size})
}

func readBriefFile(file briefops.File) ([]byte, error) {
	if file.Size < 0 || file.Size > 100*1024*1024 || len(file.Name) == 0 || len(file.Name) > 255 || strings.ContainsAny(file.Name, "/\\\x00\r\n") {
		return nil, fmt.Errorf("invalid file metadata")
	}
	for _, r := range file.Name {
		if unicode.IsControl(r) {
			return nil, fmt.Errorf("invalid file name")
		}
	}
	before, err := os.Lstat(file.Path)
	if err != nil || !before.Mode().IsRegular() || before.Size() != file.Size {
		return nil, fmt.Errorf("staged file unavailable or changed")
	}
	f, err := openBriefFileNoFollow(file.Path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	opened, err := f.Stat()
	if err != nil || !opened.Mode().IsRegular() || !os.SameFile(before, opened) {
		return nil, fmt.Errorf("staged file replaced")
	}
	if !briefFileIdentityMatches(f, opened, file) {
		return nil, fmt.Errorf("staged file identity changed")
	}
	data, err := io.ReadAll(io.LimitReader(f, file.Size+1))
	if err != nil || int64(len(data)) != file.Size {
		return nil, fmt.Errorf("staged file size changed")
	}
	h := sha256.Sum256(data)
	if hex.EncodeToString(h[:]) != strings.ToLower(file.SHA256) {
		return nil, fmt.Errorf("staged file digest changed")
	}
	return data, nil
}

func (p *briefProvider) CreateGroup(ctx context.Context, req briefops.Request) (string, []byte, error) {
	if req.Group == nil {
		return "", nil, briefops.BeforeDispatch(fmt.Errorf("group request missing"))
	}
	members := make([]types.JID, 0, len(req.Group.Members))
	for _, raw := range req.Group.Members {
		jid, err := briefTarget(raw)
		if err != nil || jid.Server == types.GroupServer {
			return "", nil, briefops.BeforeDispatch(fmt.Errorf("invalid group member"))
		}
		members = append(members, jid)
	}
	info, err := p.wa.CreateGroup(ctx, wa.CreateGroupRequest{Name: req.Group.Name, Participants: members})
	if err != nil {
		return "", nil, err
	}
	if info == nil || info.JID.IsEmpty() {
		return "", nil, fmt.Errorf("provider group identity unavailable")
	}
	envelope, err := encodeBriefGroupEnvelope(req, info)
	return info.JID.String(), envelope, err
}

func encodeBriefGroupEnvelope(req briefops.Request, info *types.GroupInfo) ([]byte, error) {
	participants := make([]map[string]any, 0, len(info.Participants))
	for _, part := range info.Participants {
		participants = append(participants, map[string]any{"jid": part.JID.String(), "phoneJid": part.PhoneNumber.String(), "lid": part.LID.String(), "error": part.Error})
	}
	return json.Marshal(map[string]any{"kind": "create-group", "accountJid": req.AccountJID, "jid": info.JID.String(), "name": info.Name, "participants": participants, "createdAt": info.GroupCreated.UTC().Format(time.RFC3339Nano)})
}

func briefAckEnvelope(req briefops.Request, ack whatsmeow.SendResponse, msg *waProto.Message, kind string, file map[string]any) ([]byte, error) {
	wire, err := protojson.Marshal(msg)
	if err != nil {
		return nil, err
	}
	return json.Marshal(map[string]any{"kind": kind, "accountJid": req.AccountJID, "nativeId": string(ack.ID), "chatJid": ack.Chat.String(), "senderJid": ack.Sender.String(), "serverTimestamp": ack.Timestamp.UTC().Format(time.RFC3339Nano), "wireMessage": json.RawMessage(wire), "file": file})
}
