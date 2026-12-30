// The rail and the thread as the views read them: what a conversation's row
// says, and what a thread shows between its header and its composer. The twin
// of the derivations in web/src/store.ts and web/src/components.
//
// DERIVED, NOT STORED, wherever the two could disagree (Invariant 3). There
// is no stored unread count: the rail's badge and the thread's "N NEW" rule
// start from one derivation over `first_unread_seq` and the messages held, and
// the rule is then held for the visit while the badge follows what this device
// has read. Neither counts your own messages — you cannot have an unread
// message you sent. A transcript's word count is derived from the text on
// screen. A stamp is derived from `now`.
//
// These are view models. An enrolled device's are built from the journal and
// the outbox by store/app_store.dart; the specimen screen's and the widget
// tests' are fixtures (fixtures.dart).

import 'package:flutter/foundation.dart';

import 'link.dart';
import 'status.dart';
import 'when.dart';

enum ConversationKind { group, direct, self }

/// Where a voice note's transcript stands, as the server last said. The
/// wire's `TranscriptState`, kept apart from the text so that "no text" is not
/// read as "still coming" (CANT-220 rulings 5 and 6).
enum TranscriptStatus {
  /// The job has not finished. The only state drawn as `TRANSCRIBING`.
  pending,
  ready,

  /// The job failed, and there will be no transcript.
  failed,

  /// A state this build does not know. Nothing is claimed about it.
  unknown,
}

/// A voice note as a message carries it. [peaks] are the server's, 0–100: the
/// waveform is computed there, never on a client.
@immutable
class VoiceNote {
  // ignore: prefer_initializing_formals — the parameter is `status`, the field is private.
  const VoiceNote({required this.duration, required this.peaks, this.transcript, this.eta, TranscriptStatus? status}) : _status = status;

  final Duration duration;
  final List<int> peaks;

  /// The transcript's text, held only once it is ready.
  final String? transcript;

  /// The server's estimate of the work left on a pending transcript, when it
  /// sent one. Never derived here: the wire says a client must not invent it.
  final Duration? eta;
  final TranscriptStatus? _status;

  /// A note built without a status has one by its text: a fixture's, or one
  /// of your own that has not left this device.
  TranscriptStatus get status => _status ?? (transcript == null ? TranscriptStatus.pending : TranscriptStatus.ready);
}

@immutable
class ImageAttachment {
  const ImageAttachment({required this.filename, required this.width, required this.height, this.url, this.placeholder, this.bytes});

  final String filename;
  final int width;
  final int height;

  /// The wire's `url`, `/media/...`, which the store fetches (CANT-467). Null
  /// only in the fixtures, which have no picture to name.
  final String? url;

  /// The blurhash. Null when the server sent none.
  final String? placeholder;
  final int? bytes;
}

/// A link preview card as a message carries it: a snapshot of what the
/// server's own fetch saw (CANT-308). Page-chosen text, drawn as plain text;
/// the host shown is derived from [url] and nothing else.
@immutable
class LinkPreviewView {
  const LinkPreviewView({
    required this.url,
    this.title,
    this.description,
    this.imageUrl,
    this.imageWidth,
    this.imageHeight,
    this.placeholder,
    this.finalHost,
  });

  final String url;
  final String? title;
  final String? description;
  final String? imageUrl;
  final int? imageWidth;
  final int? imageHeight;

  /// The blurhash.
  final String? placeholder;

  /// The host the fetch landed on, set by the server only when it left the
  /// pasted site (CANT-331). Its presence is the whole instruction to draw the
  /// second host; no client decides "same site".
  final String? finalHost;

  String get host => linkHost(url);

  /// [finalHost] as the card shows it, or null when there is none to show.
  String? get shownFinalHost => finalHost == null || finalHost!.trim().isEmpty ? null : linkFinalHost(finalHost!);

  String? get cleanTitle => _clean(title);
  String? get cleanDescription => _clean(description);

  static String? _clean(String? s) {
    final c = s == null ? '' : cleanPageText(s);
    return c.isEmpty ? null : c;
  }

  /// A card with an image box: dimensions and a hash, both. With either
  /// missing it is text-only, because a ratio is never guessed.
  bool get hasImage => imageWidth != null && imageWidth! > 0 && imageHeight != null && imageHeight! > 0 && placeholder != null && placeholder!.isNotEmpty;

  /// Nothing but a host: an empty preview, which is no card at all.
  bool get isEmpty => cleanTitle == null && cleanDescription == null && !hasImage;
}

/// The "N NEW" rule: it sits above the message holding seq [before] and says
/// [count].
@immutable
class ThreadRule {
  const ThreadRule({required this.before, required this.count});

  final int before;
  final int count;
}

/// What this device's read marks say of one conversation
/// (`ReadMarks`, schema/vectors/read-mark.json).
@immutable
class ReadState {
  const ReadState({required this.badge, this.rule});

  final int badge;

  /// Held for the visit; null for a conversation that is not open.
  final ThreadRule? rule;
}

@immutable
class ThreadMessage {
  const ThreadMessage({
    required this.id,
    required this.seq,
    required this.authorId,
    required this.authorName,
    required this.at,
    required this.mine,
    this.text,
    this.voice,
    this.image,
    this.link,
    this.status = MessageStatus.sent,
    this.readBy,
    this.failure,
    this.retrying = false,
    this.clientId,
  });

  /// The sender's own id for it, when known: what stays the same as an entry
  /// of yours becomes the server's record.
  final String? clientId;

  final String id;
  final int seq;
  final String authorId;
  final String authorName;
  final DateTime at;
  final bool mine;
  final String? text;
  final VoiceNote? voice;
  final ImageAttachment? image;

  /// The card for a URL in the text, when the sender's preview settled.
  final LinkPreviewView? link;

  /// Rendered on your own messages only.
  final MessageStatus status;
  final int? readBy;

  /// Why a failed send failed, in the server's or the outbox's words.
  final String? failure;

  /// An unsent message held under backoff past its third retryable refusal:
  /// the outbox's, and what turns QUEUED into RETRYING (CANT-36 ruling 3 C).
  final bool retrying;
}

@immutable
class ConversationView {
  const ConversationView({
    required this.id,
    required this.kind,
    required this.name,
    required this.memberCount,
    required this.messages,
    this.firstUnreadSeq,
    this.muted = false,
    this.typing = const [],
    this.secure = true,
    this.unacked = 0,
    this.read,
  });

  /// This device's read marks for it. Null where there are none — a fixture —
  /// and then the badge and the rule are the record's alone.
  final ReadState? read;

  final String id;
  final ConversationKind kind;
  final String name;
  final int memberCount;

  /// The log in seq order, then the tail: the last [unacked] of these.
  final List<ThreadMessage> messages;
  final int? firstUnreadSeq;
  final bool muted;

  /// The display names of the people typing, in the order each started.
  final List<String> typing;

  /// Whether the address these messages travel to is `https`. The store sets
  /// it from the stored address's scheme (store/address.dart); a fixture is
  /// the canvas, which is drawn over TLS.
  final bool secure;

  /// How many of [messages], at its end, are your own outbox entries the
  /// server has not acked. They are drawn after the log whatever their age: an
  /// entry has no seq to be placed by.
  final int unacked;

  /// What the rail says this conversation last held: the newer of the log's
  /// last message and the tail's, by time (`lastMessageOf` in
  /// web/src/store.ts). A send moves the preview, the marker and the room's
  /// place the moment it is composed, and a failed one from this morning does
  /// not sit over a reply from this afternoon.
  ThreadMessage? get last {
    if (messages.isEmpty) return null;
    final entry = unacked > 0 ? messages.last : null;
    final record = unacked < messages.length ? messages[messages.length - unacked - 1] : null;
    if (entry == null || record == null) return entry ?? record;
    return entry.at.isBefore(record.at) ? record : entry;
  }

  /// The unread messages: what the rail's badge counts.
  int get newCount => read?.badge ?? _recordCount;

  /// The thread's "N NEW" rule, or null when there is none to draw.
  ThreadRule? get rule {
    final held = read;
    if (held != null) return held.rule;
    final from = firstUnreadSeq;
    final count = _recordCount;
    return from == null || count == 0 ? null : ThreadRule(before: from, count: count);
  }

  int get _recordCount {
    final from = firstUnreadSeq;
    if (from == null) return 0;
    return messages.where((m) => m.seq >= from && !m.mine).length;
  }

  /// The thread header's second line. TLS, not E2E: the server can read
  /// these messages, and a badge asserting otherwise is the one claim this
  /// surface must not make (D1). And TLS only where it is: over an `http`
  /// address the last word is CLEARTEXT, because that is what the link is.
  String get subtitle {
    final transport = secure ? 'TLS' : 'CLEARTEXT';
    return switch (kind) {
      // A conversation with only yourself states the one membership fact the
      // server keeps; its last word is derived like every other (CANT-254).
      ConversationKind.self => 'JUST YOU · $transport',
      ConversationKind.group => '$memberCount MEMBERS · $transport',
      ConversationKind.direct => 'DIRECT · $transport',
    };
  }
}

/// Two letters for an avatar tile: first and last initial, or the first two
/// letters of a single name.
String initials(String name) {
  final parts = name.trim().split(RegExp(r'\s+')).where((p) => p.isNotEmpty).toList();
  if (parts.isEmpty) return '';
  if (parts.length == 1) return parts.first.substring(0, parts.first.length < 2 ? parts.first.length : 2).toUpperCase();
  return (parts.first[0] + parts.last[0]).toUpperCase();
}

/// The rail's preview line for a conversation: its last message, said the way
/// its kind says it. A room's preview carries a first name; a direct's needs
/// none — the row is already the person.
String preview(ConversationView c) {
  final m = c.last;
  if (m == null) return '';
  final voice = m.voice;
  final String body;
  if (voice != null) {
    // "Pending" is the server's word for a note it holds and has not
    // transcribed yet. One of your own that never left this device is not
    // pending anything, and does not say so.
    final unsent = m.mine &&
        (m.status == MessageStatus.failed || m.status == MessageStatus.queued || m.status == MessageStatus.sending);
    // And only a pending one says so: a failed transcript is not coming, and
    // a state this build does not know is not claimed to be.
    body = voice.status == TranscriptStatus.pending && !unsent
        ? 'transcript pending · ${clock(voice.duration)}'
        : 'voice note · ${clock(voice.duration)}';
  } else if (m.image != null && (m.text == null || m.text!.isEmpty)) {
    body = 'photo';
  } else {
    body = m.text ?? '';
  }
  // Every message in a conversation with yourself is yours, so `You:` would
  // prefix every row: its preview is the bare body (CANT-254 ruling 2, A).
  if (c.kind == ConversationKind.self) return body;
  if (m.mine) return 'You: $body';
  return c.kind == ConversationKind.group ? '${m.authorName.split(' ').first}: $body' : body;
}

/// What sits at the right of a rail row's second line.
enum RailMarkKind { none, count, muted, status }

@immutable
class RailMark {
  const RailMark(this.kind, {this.count = 0, this.status, this.retrying = false});

  final RailMarkKind kind;
  final int count;
  final MessageStatus? status;
  final bool retrying;
}

/// The trailing marker: the unread count, else MUTED, else your own last
/// message's delivery state. [open] is whether this conversation is the one
/// last opened, and [threadLeft] whether its thread is off the screen again.
RailMark railMark(ConversationView c, {bool open = false, bool threadLeft = false}) {
  final unread = c.newCount;
  // The open row carries no marker, as the canvas draws it: its accent bar
  // already says where you are. Left behind, it still counts what is unread.
  if (open && !(threadLeft && unread > 0)) return const RailMark(RailMarkKind.none);
  if (unread > 0) return RailMark(RailMarkKind.count, count: unread);
  if (c.muted) return const RailMark(RailMarkKind.muted);
  final m = c.last;
  if (m != null && m.mine) return RailMark(RailMarkKind.status, status: m.status, retrying: m.retrying);
  return const RailMark(RailMarkKind.none);
}

/// Whether a row has gone quiet and dims its name. Deliberate call 05 rejects
/// bold-name-for-unread; this contrast replaces it. As the narrow canvas
/// draws it: a row with something unread stays bright, and so does the open
/// one; otherwise a row dims once its last message is from another day, or is
/// somebody else's that you have read.
///
/// The web client's rule is the desktop canvas's, "not today", which leaves a
/// read row from this morning bright. The narrow canvas dims that row (Nadia,
/// 09:41), and this follows the canvas it is built against.
bool isQuiet(ConversationView c, DateTime now, {bool open = false}) {
  final m = c.last;
  if (m == null || open || c.newCount > 0) return false;
  return !sameDay(m.at, now) || !m.mine;
}

/// One row of a thread, in the order it is drawn.
sealed class ThreadRow {
  const ThreadRow();
}

/// A date separator: `15 AUG`.
class DayRow extends ThreadRow {
  const DayRow(this.day);

  final DateTime day;
}

/// The "N NEW" rule, above the first unread message.
class NewRow extends ThreadRow {
  const NewRow(this.count);

  final int count;
}

/// One author's run of messages. The header — avatar, name, time — is the
/// group's, and continuation lines drop it entirely (narrow call M1).
class GroupRow extends ThreadRow {
  const GroupRow(this.messages);

  final List<ThreadMessage> messages;

  ThreadMessage get first => messages.first;
}

/// Lays a conversation out as rows. A group breaks on a new author, a new
/// day, and the unread rule; nothing else splits one.
List<ThreadRow> threadRows(ConversationView c) {
  final rows = <ThreadRow>[];
  final rule = c.rule;
  var ruled = false;
  List<ThreadMessage>? run;
  ThreadMessage? previous;
  for (final m in c.messages) {
    var broke = false;
    if (previous == null || !sameDay(previous.at, m.at)) {
      rows.add(DayRow(m.at));
      broke = true;
    }
    // Above the first message that is new to you: your own are never new, so
    // the rule sits above the first of somebody else's at or past its seq.
    if (!ruled && rule != null && m.seq >= rule.before && !m.mine) {
      rows.add(NewRow(rule.count));
      ruled = broke = true;
    }
    if (broke || run == null || previous!.authorId != m.authorId) {
      run = [m];
      rows.add(GroupRow(run));
    } else {
      run.add(m);
    }
    previous = m;
  }
  return rows;
}
