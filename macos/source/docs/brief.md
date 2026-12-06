# brief

Read when: calling or changing the bounded `wacli brief` protocol that the Brief app uses for explicit writes.

`wacli brief` is the only write surface that Brief uses. It is separate from `wacli send`. It does not use the legacy send retry wrapper, the registration warmup, the rapid-send warning or the post-send wait. Each command reads one JSON object on stdin and writes one JSON line on stdout.

## Commands

```bash
wacli brief recipient-check   < check.json
wacli brief execute           < request.json
wacli brief operation-status  < lookup.json
wacli brief erase-message     < erase.json
```

## Common rules

- The input limit is 1 MiB. Unknown fields, trailing data and a second JSON value are refused.
- `protocolVersion` must be `1`.
- An error exit prints a fixed code only: `send-unsettled`, `store-binding-mismatch` or `brief-operation-failed`. Errors never contain identifiers, paths, message text or emoji.
- Only `execute` for the `reaction` kind connects without the initial available presence and sends no available or typing presence, while the `text`, `file` and `create-group` kinds and `recipient-check` keep the base connect, which can send the initial available presence.
- `execute` writes a durable operation ledger in `wacli.db` (extension schema version 1, table `brief_operations`).

## execute request

| Field | Type | Rule |
|---|---|---|
| `protocolVersion` | number | Must be `1`. |
| `operationId` | string | Necessary. 1 to 256 characters. One operation per ID. |
| `authorizationId` | string | Necessary. Consumed one time. Not part of the digest. |
| `requestDigest` | string | Optional. If present, it must equal the canonical digest. |
| `accountJid` | string | Necessary. Must equal the linked account. |
| `storeBinding` | string | Necessary. The first operation binds the store. Later operations must match. |
| `kind` | string | `text`, `file`, `create-group` or `reaction`. |
| `targetJid` | string | The chat. Absent for `create-group`. |
| `text`, `mentions`, `quote` | | `text` and `file` kinds only. |
| `file` | object | `file` kind only. |
| `group` | object | `create-group` kind only. |
| `reaction` | object | `reaction` kind only. |

## Authorization and replay

1. The helper validates the request and its digest before it opens a connection.
2. If `operationId` is already in the ledger, the helper compares `authorizationId`, `accountJid`, `storeBinding` and the digest. If all match, it returns the recorded result and sends nothing. If one differs, it refuses the request.
3. If `authorizationId` is already consumed by another operation, the helper refuses the request.
4. The helper reserves the native message ID and commits the operation as `started` before dispatch.
5. The helper calls WhatsApp one time. It never repeats the call.

## execute result

```json
{"operationId":"...","state":"acknowledged","requestDigest":"<64 hex>","nativeId":"...","envelope":{...}}
```

| `state` | Meaning |
|---|---|
| `acknowledged` | WhatsApp returned the native ID. `nativeId` and `envelope` are present. |
| `uncertain` | Dispatch started, but no acknowledgement is recorded. Do not send again. Read the source. |
| `uploading` | A file upload is in progress. |
| `failed-before-dispatch` | Nothing was sent. `reason` is a fixed code. |

Reason codes: `pre-dispatch-failed`, `upload-interrupted`, `target-unavailable` (reaction only).

## Kind `reaction`

The `reaction` kind sends, replaces or removes the linked user's own emoji reaction on one held message.

```json
{
  "protocolVersion": 1,
  "operationId": "op-react-2",
  "authorizationId": "auth-react-2",
  "requestDigest": "5153123f3dfbe4d0fae7e7cc41747063aa45f89869748b1db32e8a8d70eb3fe0",
  "accountJid": "14155550001@s.whatsapp.net",
  "storeBinding": "store-epoch-1",
  "kind": "reaction",
  "targetJid": "14155550002@s.whatsapp.net",
  "reaction": {"messageId": "3EB0C0FFEE", "senderJid": null, "emoji": ""}
}
```

### Request rules

- `targetJid` is the chat JID as the store holds it: `...@s.whatsapp.net`, `...@lid` or `...@g.us`. Other servers are refused.
- `reaction.messageId` is necessary. It is the ID of a message in that chat.
- If `targetJid` is a group, `reaction.senderJid` is necessary. It is the bare sender JID of the target message.
- If `targetJid` is a direct chat, `reaction.senderJid` must be `null` or absent.
- `reaction.emoji` is necessary. An empty string removes the reaction. A value is one emoji sequence: valid UTF-8, at most 64 bytes and 16 code points, at least one non-ASCII code point, and no ASCII letter, space or control character.
- `text`, `mentions`, `quote`, `file` and `group` must be absent or empty. Unknown fields in `reaction` are refused.
- These refusals occur before the ledger and before a connection. No operation is recorded.

### Dispatch rules

1. The helper reads the target message from the store. The message must exist in `targetJid`, must not be revoked, deleted or purged, and must not be a reaction row.
2. In a group, the held sender must equal `senderJid`. For the user's own message, `senderJid` must be the linked phone-number or LID JID.
3. If step 1 or step 2 fails, the result is `failed-before-dispatch` with reason `target-unavailable`. The authorization is consumed.
4. The helper builds the message with whatsmeow `BuildReaction`, the builder of `wacli send react`. In a direct chat the key names the peer for the peer's message and uses the own key for the user's own message.
5. The helper sends the message one time with the reserved native ID.

### Own reaction row

After the acknowledgement, the helper writes one row in `messages`, in the same form that sync writes for an own reaction from the phone:

| Column | Value |
|---|---|
| `chat_jid` | `targetJid` |
| `msg_id` | The native ID of the reaction message |
| `sender_jid` | The linked phone-number JID |
| `sender_name` | `me` |
| `ts` | The server timestamp of the acknowledgement |
| `from_me` | `1` |
| `reaction_to_id` | `reaction.messageId` |
| `reaction_emoji` | `reaction.emoji` (empty for a removal) |
| `display_text` | `Reacted <emoji> to <text>` or `Reacted to <text>` |

The chat's `last_message_ts` moves to the same timestamp. Each reaction is a new row. The latest own row by (`ts`, `rowid`) is the user's current reaction. A later sync of the same native ID updates the same row.

NOTE: If this write fails, the operation stays `acknowledged` and the envelope has `"stored": false`.

### Envelope

```json
{
  "kind": "reaction",
  "accountJid": "14155550001@s.whatsapp.net",
  "nativeId": "<reaction message id>",
  "chatJid": "<chat from the acknowledgement>",
  "senderJid": "<own JID from the acknowledgement>",
  "serverTimestamp": "2026-11-18T09:30:00Z",
  "wireMessage": {"reactionMessage": {...}},
  "file": null,
  "reaction": {"targetMessageId": "3EB0C0FFEE", "senderJid": null, "emoji": ""},
  "stored": true
}
```

The keys are in encoding/json order (sorted). `reaction` repeats the request values.

## Canonical digest

`requestDigest` is the lowercase hex SHA-256 of the canonical JSON bytes. The canonical JSON is Go `encoding/json` output with these rules:

- The keys are in this order: `protocolVersion`, `operationId`, `accountJid`, `storeBinding`, `kind`, `targetJid`, `text`, `mentions`, `quote`, `file`, `group`, `reaction`.
- `authorizationId` and `requestDigest` are not in the canonical JSON.
- `targetJid` and `text` are absent when empty. `mentions` is absent when empty. `quote`, `file`, `group` and `reaction` are absent when not set.
- `reaction` always has the keys `messageId`, `senderJid`, `emoji`, in that order. `senderJid` is `null` for a direct chat. `emoji` is `""` for a removal.
- There is no whitespace. `<`, `>` and `&` are written as `<`, `>` and `&`. U+2028 and U+2029 are written as ` ` and ` `. Other non-ASCII characters are raw UTF-8.

### Test vectors

Group add:

```text
{"protocolVersion":1,"operationId":"op-react-1","accountJid":"14155550001@s.whatsapp.net","storeBinding":"store-epoch-1","kind":"reaction","targetJid":"120363000000000001@g.us","reaction":{"messageId":"3EB0C0FFEE","senderJid":"14155550002@s.whatsapp.net","emoji":"👍"}}
sha256 04ecf1a9c45b4edef92fe5b748e07e2919e050dcafe3d25fe822bb3a3db8de70
```

Direct removal:

```text
{"protocolVersion":1,"operationId":"op-react-2","accountJid":"14155550001@s.whatsapp.net","storeBinding":"store-epoch-1","kind":"reaction","targetJid":"14155550002@s.whatsapp.net","reaction":{"messageId":"3EB0C0FFEE","senderJid":null,"emoji":""}}
sha256 5153123f3dfbe4d0fae7e7cc41747063aa45f89869748b1db32e8a8d70eb3fe0
```

`internal/briefops/reaction_test.go` pins both vectors.

## operation-status

```json
{"protocolVersion":1,"operationId":"op-react-2","accountJid":"14155550001@s.whatsapp.net","storeBinding":"store-epoch-1"}
```

The command opens the ledger read-only, takes no store lock and does not connect. It returns the recorded result for every kind, `reaction` included, in the `execute` result shape. A `started` operation is reported as `uncertain`.
