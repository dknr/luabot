package main

import (
	"context"
	"io"
	"net/http"
	"time"

	lua "github.com/Shopify/go-lua"
	"maunium.net/go/mautrix"
	"maunium.net/go/mautrix/event"
	"maunium.net/go/mautrix/id"
)

// sendOpts is the parsed form of a bot.send / bot.reply opts table.
type sendOpts struct {
	body          string
	formattedBody string
	format        string // "html" or ""
	msgType       string // "text", "notice", "emote"
}

func parseSendOpts(l *lua.State, index int) sendOpts {
	var o sendOpts
	o.msgType = "text"
	o.body, _ = getStringField(l, index, "body")
	o.formattedBody, _ = getStringField(l, index, "formatted_body")
	o.format, _ = getStringField(l, index, "format")
	if mt, ok := getStringField(l, index, "msg_type"); ok && mt != "" {
		o.msgType = mt
	}
	return o
}

func (o sendOpts) toContent() *event.MessageEventContent {
	var mt event.MessageType
	switch o.msgType {
	case "notice":
		mt = event.MsgNotice
	case "emote":
		mt = event.MsgEmote
	default:
		mt = event.MsgText
	}
	c := &event.MessageEventContent{MsgType: mt, Body: o.body}
	if o.format == "html" && o.formattedBody != "" {
		c.Format = event.FormatHTML
		c.FormattedBody = o.formattedBody
	}
	return c
}

func (ss *scriptState) ctxOrBackground() context.Context {
	if ss.ctx != nil {
		return ss.ctx
	}
	return context.Background()
}

// bot.reply(evt, opts) sends a threaded reply to the event passed to the
// handler. The original event is looked up by id from the dispatch registry.
func (ss *scriptState) botReply(l *lua.State) int {
	if !l.IsTable(1) || !l.IsTable(2) {
		lua.Errorf(l, "bot.reply expects (event table, opts table)")
	}
	idStr, ok := getStringField(l, 1, "id")
	if !ok {
		lua.Errorf(l, "bot.reply: event table has no id")
	}
	orig, ok := ss.engine.lookup(id.EventID(idStr))
	if !ok {
		lua.Errorf(l, "bot.reply: unknown or expired event id %q", idStr)
	}
	content := parseSendOpts(l, 2).toContent()
	content.SetReply(orig)
	if _, err := ss.engine.bot.Client().SendMessageEvent(ss.ctxOrBackground(), orig.RoomID, event.EventMessage, content); err != nil {
		lua.Errorf(l, "bot.reply: %v", err)
	}
	return 0
}

// bot.send(room_id, text | opts) sends a new message to a room and
// returns the sent event's ID.
func (ss *scriptState) botSend(l *lua.State) int {
	roomID := lua.CheckString(l, 1)
	var o sendOpts
	if l.IsTable(2) {
		o = parseSendOpts(l, 2)
	} else {
		o = sendOpts{body: lua.CheckString(l, 2), msgType: "text"}
	}
	resp, err := ss.engine.bot.Client().SendMessageEvent(ss.ctxOrBackground(), id.RoomID(roomID), event.EventMessage, o.toContent())
	if err != nil {
		lua.Errorf(l, "bot.send: %v", err)
	}
	l.PushString(string(resp.EventID))
	return 1
}

// bot.download(evt [, opts]) -> data, content_type | nil, err
// Downloads the media attached to evt (url, or the encrypted file field in
// encrypted rooms, decrypted client-side). opts: max_bytes (default 5 MiB).
// The content type is sniffed from the decrypted bytes.
func (ss *scriptState) botDownload(l *lua.State) int {
	if !l.IsTable(1) {
		lua.Errorf(l, "bot.download expects (event table [, opts])")
	}
	idStr, ok := getStringField(l, 1, "id")
	if !ok {
		lua.Errorf(l, "bot.download: event table has no id")
	}
	orig, ok := ss.engine.lookup(id.EventID(idStr))
	if !ok {
		lua.Errorf(l, "bot.download: unknown or expired event id %q", idStr)
	}
	content := orig.Content.AsMessage()
	if content == nil {
		l.PushNil()
		l.PushString("event is not a message")
		return 2
	}
	mediaURL := content.URL
	if mediaURL == "" && content.File != nil {
		mediaURL = content.File.URL
	}
	if mediaURL == "" {
		l.PushNil()
		l.PushString("no media URL in event")
		return 2
	}
	resolved, err := mediaURL.Parse()
	if err != nil {
		l.PushNil()
		l.PushString(err.Error())
		return 2
	}
	maxBytes := int64(defaultMaxBody)
	if !l.IsNoneOrNil(2) {
		if !l.IsTable(2) {
			lua.Errorf(l, "bot.download: opts must be a table")
		}
		if mb, ok := getNumberField(l, 2, "max_bytes"); ok && mb > 0 {
			maxBytes = int64(mb)
		}
	}
	resp, err := ss.engine.bot.Client().Download(ss.ctxOrBackground(), resolved)
	if err != nil {
		l.PushNil()
		l.PushString(err.Error())
		return 2
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxBytes+1))
	if err != nil {
		l.PushNil()
		l.PushString(err.Error())
		return 2
	}
	if int64(len(raw)) > maxBytes {
		l.PushNil()
		l.PushString("media exceeds max_bytes")
		return 2
	}
	data := raw
	if content.File != nil {
		dec, err := content.File.Decrypt(raw)
		if err != nil {
			l.PushNil()
			l.PushString(err.Error())
			return 2
		}
		data = dec
	}
	l.PushString(string(data))
	l.PushString(http.DetectContentType(data))
	return 2
}

// bot.join(room_id) joins a room (used to accept invites).
func (ss *scriptState) botJoin(l *lua.State) int {
	if _, err := ss.engine.bot.Client().JoinRoomByID(ss.ctxOrBackground(), id.RoomID(lua.CheckString(l, 1))); err != nil {
		lua.Errorf(l, "bot.join: %v", err)
	}
	return 0
}

// bot.upload(data, filename, content_type) -> mxc URI | nil, err
// Uploads raw bytes (a Lua string) to the homeserver media store.
func (ss *scriptState) botUpload(l *lua.State) int {
	data, ok := l.ToString(1)
	if !ok {
		lua.Errorf(l, "bot.upload expects (data, filename, content_type)")
	}
	resp, err := ss.engine.bot.Client().UploadMedia(ss.ctxOrBackground(), mautrix.ReqUploadMedia{
		ContentBytes: []byte(data),
		ContentType:  lua.CheckString(l, 3),
		FileName:     lua.CheckString(l, 2),
	})
	if err != nil {
		l.PushNil()
		l.PushString(err.Error())
		return 2
	}
	l.PushString(resp.ContentURI.String())
	return 1
}

// bot.send_image(evt, mxc, filename, content_type) -> true | nil, err
// Sends an m.image message threaded as a reply to evt, using a previously
// uploaded MXC URI.
func (ss *scriptState) botSendImage(l *lua.State) int {
	idStr, ok := getStringField(l, 1, "id")
	if !l.IsTable(1) || !ok {
		lua.Errorf(l, "bot.send_image expects (event table, mxc, filename, content_type)")
	}
	orig, ok := ss.engine.lookup(id.EventID(idStr))
	if !ok {
		lua.Errorf(l, "bot.send_image: unknown or expired event id %q", idStr)
	}
	filename := lua.CheckString(l, 3)
	content := &event.MessageEventContent{
		MsgType: event.MsgImage,
		Body:    filename,
		URL:     id.ContentURIString(lua.CheckString(l, 2)),
		Info: &event.FileInfo{
			MimeType: lua.CheckString(l, 4),
			Size:     0,
		},
	}
	content.SetReply(orig)
	if _, err := ss.engine.bot.Client().SendMessageEvent(ss.ctxOrBackground(), orig.RoomID, event.EventMessage, content); err != nil {
		l.PushNil()
		l.PushString(err.Error())
		return 2
	}
	l.PushBoolean(true)
	return 1
}

// bot.typing(room_id, on, timeout_sec) sets the typing indicator. timeout_sec
// defaults to 30 when omitted.
func (ss *scriptState) botTyping(l *lua.State) int {
	roomID := id.RoomID(lua.CheckString(l, 1))
	on := l.ToBoolean(2)
	timeout := 30 * time.Second
	if secs, ok := l.ToNumber(3); ok && secs > 0 {
		timeout = time.Duration(secs * float64(time.Second))
	}
	if _, err := ss.engine.bot.Client().UserTyping(ss.ctxOrBackground(), roomID, on, timeout); err != nil {
		lua.Errorf(l, "bot.typing: %v", err)
	}
	return 0
}

// bot.react(room_id, event_id, emoji) adds a reaction.
func (ss *scriptState) botReact(l *lua.State) int {
	if _, err := ss.engine.bot.Client().SendReaction(ss.ctxOrBackground(),
		id.RoomID(lua.CheckString(l, 1)), id.EventID(lua.CheckString(l, 2)), lua.CheckString(l, 3)); err != nil {
		lua.Errorf(l, "bot.react: %v", err)
	}
	return 0
}
