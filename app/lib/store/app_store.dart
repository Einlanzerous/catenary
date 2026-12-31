// The store: the journal and the outbox, projected into what the rail, the
// thread and the banner read. The twin of the session half of web/src/store.ts
// and of `connectionInfo` in web/src/transport/status.ts.
//
// EVERY RECORD IN HERE CAME FROM A SERVER, OR FROM THIS DEVICE'S OWN OUTBOX,
// and the two never mix. The journal is `catenary_client`'s, projected by its
// `project` and `projectApplied`: `project` over what the file already holds,
// then `projectApplied` folded over every `Applied` after it. What you have
// written and the server has not stored is the outbox's, and is laid after the
// log as a tail, not placed in it — it has no `seq` of its own to be placed by.
//
// TWO VOCABULARIES, ONE ENUM (store/status.dart). `queued`, `sending` and
// `failed` come only from the outbox: they are a message's relationship to its
// outbox, which the server has no opinion on (Invariant 3). `delivered` and
// `read` come only from the wire's `DeliveryState`. `sent` comes from the
// wire, or from the outbox's ack until the record arrives: an ack says the
// server stored the message, which is all `sent` claims (CANT-220 ruling 4,
// which supersedes CANT-200's narrower wording on this point). [deliveryStatus]
// and [outboxStatus] are the only two places a `MessageStatus` is made here.
//
// RULING 2 → THE UI ISOLATE. This is a `ChangeNotifier` the widgets listen to,
// on the isolate they run on. Nothing outside lib/store/ imports
// `package:catenary_client`, and a store method that sends, reads, types,
// retries or discards returns a `Future`, so a later move to a background
// isolate changes this file and no widget. test/store_boundary_test.dart holds
// both. The controls' commands are the four below `start`: [send], [retry],
// [discard] and [retryNow]. Each is a `Future`, and none returns before the
// outbox or the transport has taken the call. `typing` is not here: no widget
// sends it yet.
//
// WHAT HAS BEEN READ IS `ReadMarks`'S (CANT-455), one per session. The widgets
// report what is on screen ([openThread], [leaveThread], [setThreadShown],
// [setFront], [setVisible]) and read the badge and the rule back off the
// [ConversationView]; nothing here or above sends a `read` itself.

import 'dart:async';
import 'dart:io';
import 'dart:math' as math;

import 'package:catenary_client/catenary_client.dart';
import 'package:catenary_wire/catenary_wire.dart' as wire;
import 'package:flutter/foundation.dart';

import 'address.dart';
import 'attach.dart';
import 'connection.dart';
import 'conversation.dart';
import 'devices.dart';
import 'enrollment.dart';
import 'ensure_self.dart';
import 'open_conversation.dart';
import 'picture_cache.dart';
import 'picture_source.dart';
import 'pictures.dart';
import 'session.dart';
import 'start.dart';
import 'status.dart';
import 'voice.dart';
import 'wake.dart';

/// What the banner reads, from what the transport knows. Pure: [now]
/// (wall-clock ms) and [online] are passed in. Follows `connectionInfo` in
/// web/src/transport/status.ts branch for branch.
///
/// TERMINAL FIRST, because neither terminal ends on a network change (CANT-31
/// §6): an offline device that is also terminal is told it is terminal. Then
/// `offline` when the device says so — [online] is false only once the network
/// has reported it, and null, which is not offline, until it has reported
/// anything; then `live` or `resyncing` for a ready session; and
/// `reconnecting` for everything between dials.
///
/// THE JOURNAL'S WRITE FAILURE RIDES EVERY BRANCH, by the error's name: a
/// journal that could not write is a fact about this device's storage, not
/// about the connection, and it holds until a write lands again. The
/// reference's other two extras, `refreshHold` and `tokenRefused`, are not
/// carried: no banner in either client draws them.
ConnectionView connectionInfo(TransportStatus status, {required num now, bool? online}) {
  final journalError = status.journalError?.name;
  if (status.terminal.kind != TerminalKind.none) {
    return ConnectionView(
      kind: ConnectionKind.terminal,
      terminal: status.terminal.kind == TerminalKind.protocol ? TerminalCause.protocol : TerminalCause.credential,
      journalError: journalError,
    );
  }
  if (online == false) return ConnectionView(kind: ConnectionKind.offline, journalError: journalError);
  if (status.ready) {
    if (status.caughtUp) return ConnectionView(kind: ConnectionKind.live, journalError: journalError);
    // A count toward `head_seq`, never a spinner (CANT-37), but only once
    // there is a real number to show: `headSeqTotal` is 0 until the first page
    // has named a conversation, and a 0 / 0 would itself be a claim. `synced`
    // is clamped to `total` because a live frame for a held conversation can
    // land between pages without that conversation's `head_seq` catching up
    // with it.
    if (status.headSeqTotal <= 0) return ConnectionView(kind: ConnectionKind.resyncing, journalError: journalError);
    return ConnectionView(
      kind: ConnectionKind.resyncing,
      synced: math.min(status.messages, status.headSeqTotal),
      total: status.headSeqTotal,
      journalError: journalError,
    );
  }
  final nextDialAt = status.nextDialAt;
  return ConnectionView(
    kind: ConnectionKind.reconnecting,
    attempt: math.max(1, status.attempt),
    retryIn: Duration(seconds: nextDialAt == null ? 0 : math.max(0, ((nextDialAt - now) / 1000).ceil())),
    journalError: journalError,
  );
}

/// A journal message's status: the wire's `DeliveryState`, and never one of
/// the outbox's three. A state this build does not know (the wire's `unknown`
/// sentinel) is shown as `sent`, the least a record the server holds can be.
MessageStatus deliveryStatus(wire.DeliveryState state) => switch (state) {
      wire.DeliveryState.delivered => MessageStatus.delivered,
      wire.DeliveryState.read => MessageStatus.read,
      wire.DeliveryState.sent || wire.DeliveryState.unknown => MessageStatus.sent,
    };

/// An outbox entry's status, from the outbox's own derived state. Its `sent`
/// is an entry the server has acked and whose record has not arrived yet: the
/// ack says the message is stored, which is all `sent` says.
MessageStatus outboxStatus(OutboxState state) => switch (state) {
      OutboxState.queued => MessageStatus.queued,
      OutboxState.sending => MessageStatus.sending,
      OutboxState.failed => MessageStatus.failed,
      OutboxState.sent => MessageStatus.sent,
    };

/// The rooms still behind their `head_seq`: a conversation holds fewer
/// messages than its head says exist. Derived, never stored, from the same two
/// facts `synced / total` is (`roomsPendingIn` in web/src/store.ts).
int roomsPending(Projection projection) {
  final held = <String, int>{};
  for (final m in projection.messages) {
    held[m.conversationId] = (held[m.conversationId] ?? 0) + 1;
  }
  return projection.conversations.where((c) => (held[c.id] ?? 0) < c.headSeq).length;
}

DateTime _at(String timestamp) => DateTime.parse(timestamp).toLocal();

/// A transcript's state as the thread draws it. One arm per wire value, and
/// the wire's `unknown` sentinel stays unknown: it is not folded into
/// `pending`, which would say a job is running.
TranscriptStatus transcriptStatus(wire.TranscriptState state) => switch (state) {
      wire.TranscriptState.pending => TranscriptStatus.pending,
      wire.TranscriptState.ready => TranscriptStatus.ready,
      wire.TranscriptState.failed => TranscriptStatus.failed,
      wire.TranscriptState.unknown => TranscriptStatus.unknown,
    };

/// A zero is no estimate, as in the web client, which hides a falsy one.
Duration? _eta(int? seconds) => seconds == null || seconds == 0 ? null : Duration(seconds: seconds);

/// A link attachment, as the card and the composer's chip draw it.
LinkPreviewView linkPreviewView(wire.LinkAttachment link) => LinkPreviewView(
      url: link.url,
      title: link.title,
      description: link.description,
      imageUrl: link.imageUrl,
      imageWidth: link.imageWidth,
      imageHeight: link.imageHeight,
      placeholder: link.imagePlaceholder,
      finalHost: link.finalHost,
    );

/// One journal message, as the thread shows it. [me] is the enrolled account.
ThreadMessage journalMessage(wire.Message m, {required String me, required Map<String, wire.User> users}) {
  final attachments = m.attachments ?? const <wire.Attachment>[];
  final voice = attachments.whereType<wire.VoiceAttachment>().firstOrNull;
  final image = attachments.whereType<wire.ImageAttachment>().firstOrNull;
  final link = attachments.whereType<wire.LinkAttachment>().firstOrNull;
  return ThreadMessage(
    id: m.id,
    seq: m.seq,
    authorId: m.authorId,
    authorName: users[m.authorId]?.name ?? '',
    at: _at(m.at),
    mine: m.authorId == me,
    text: m.text,
    // The peaks are the server's (Invariant 3): no client derives a waveform.
    voice: voice == null
        ? null
        : VoiceNote(
            duration: Duration(milliseconds: voice.durationMs),
            peaks: voice.peaks,
            transcript: voice.transcript.state == wire.TranscriptState.ready ? voice.transcript.text : null,
            eta: voice.transcript.state == wire.TranscriptState.pending ? _eta(voice.transcript.etaSec) : null,
            status: transcriptStatus(voice.transcript.state),
          ),
    image: image == null
        ? null
        : ImageAttachment(filename: image.filename, width: image.width, height: image.height, url: image.url, placeholder: image.placeholder, bytes: image.bytes),
    link: link == null ? null : linkPreviewView(link),
    status: deliveryStatus(m.state),
    readBy: m.readBy,
    clientId: m.clientId,
  );
}

/// One unsettled outbox entry, as the thread shows it. [seq] is where the row
/// sits: the ack's once there is one, and otherwise a place after the log that
/// the caller picks — an unacked entry has no seq, and this is not one the
/// server gave.
ThreadMessage outboxMessage(OutboxItem item, {required int seq, required Map<String, wire.User> users}) {
  final o = projectOutbox(item);
  final voice = item.entry.attachments.where((a) => a.kind == 'voice' && a.durationMs != null).firstOrNull;
  return ThreadMessage(
    id: o.clientId,
    seq: seq,
    authorId: o.authorId,
    authorName: users[o.authorId]?.name ?? '',
    at: _at(o.at),
    mine: true,
    text: o.text,
    // A note that has not left this device has no peaks: those are the
    // server's to compute, so the row shows its length and no bars.
    voice: voice == null ? null : VoiceNote(duration: Duration(milliseconds: voice.durationMs!), peaks: const []),
    status: outboxStatus(o.state),
    failure: o.error,
    retrying: o.retrying,
    clientId: o.clientId,
  );
}

/// The rail and every thread, from the journal's projection and the outbox's
/// view. Rooms and directs come back in one list, most recent first; the rail
/// splits them by kind and keeps this order.
///
/// A thread is the journal's records and the outbox's acked entries by `seq`,
/// then the unacked entries as a tail, in the outbox's own order. An entry
/// whose record the journal already holds is not shown twice: a record settles
/// its entry a moment after it lands, and the record is the one that stays.
///
/// [typing] is the server's `typing` frames by conversation: user ids in the
/// order each started, which the naming rule depends on. [secure] is whether
/// the stored address is `https` (`addressIsSecure`).
List<ConversationView> conversationViews({
  required Projection projection,
  required List<OutboxItem> outbox,
  required String me,
  required bool secure,
  Map<String, List<String>> typing = const {},
  ReadState Function(String conversationId)? read,
}) {
  final users = projection.users;
  final records = <String, List<wire.Message>>{};
  final heldClientIds = <String>{};
  final heldIds = <String>{};
  for (final m in projection.messages) {
    (records[m.conversationId] ??= []).add(m);
    heldIds.add(m.id);
    final clientId = m.clientId;
    if (clientId != null) heldClientIds.add(clientId);
  }
  final acked = <String, List<OutboxItem>>{};
  final tails = <String, List<OutboxItem>>{};
  for (final item in outbox) {
    final ack = item.ack;
    if (heldClientIds.contains(item.entry.clientId) || (ack != null && heldIds.contains(ack.messageId))) continue;
    // Placed by the SERVER's ack once there is one, never by the entry's own
    // conversation (outbox/projection.dart).
    if (ack != null) {
      (acked[ack.conversationId] ??= []).add(item);
    } else {
      (tails[item.entry.conversationId] ??= []).add(item);
    }
  }

  final views = <ConversationView>[];
  for (final c in projection.conversations) {
    final log = <ThreadMessage>[
      for (final m in records[c.id] ?? const <wire.Message>[]) journalMessage(m, me: me, users: users),
      for (final item in acked[c.id] ?? const <OutboxItem>[]) outboxMessage(item, seq: item.ack!.seq, users: users),
    ]..sort((a, b) => a.seq.compareTo(b.seq));
    var next = math.max(c.headSeq, log.isEmpty ? 0 : log.last.seq);
    final other = c.kind == wire.ConversationKind.direct ? users[c.otherMemberId] : null;
    views.add(ConversationView(
      id: c.id,
      // A kind this build does not know is listed with the rooms: `group` is
      // any number of members, which is the claim that cannot be wrong.
      kind: switch (c.kind) {
        wire.ConversationKind.direct => ConversationKind.direct,
        wire.ConversationKind.self => ConversationKind.self,
        _ => ConversationKind.group,
      },
      // A direct is titled by the other member's live name, and by the
      // record's own only until that `User` is held (CANT-141).
      name: other?.name ?? c.name,
      memberCount: c.memberCount,
      messages: [
        ...log,
        for (final item in tails[c.id] ?? const <OutboxItem>[]) outboxMessage(item, seq: ++next, users: users),
      ],
      firstUnreadSeq: c.firstUnreadSeq,
      muted: c.muted ?? false,
      typing: [
        for (final id in typing[c.id] ?? const <String>[])
          if (users[id] != null) users[id]!.name,
      ],
      secure: secure,
      unacked: tails[c.id]?.length ?? 0,
      read: read?.call(c.id),
    ));
  }
  // Most recent first, by what the rail says each last held (`last`: the newer
  // of the log's end and the tail's); a conversation with nothing in it sorts
  // last. Equal stamps keep the projection's order, which is by id.
  final epoch = DateTime.fromMillisecondsSinceEpoch(0);
  final ordered = [for (var i = 0; i < views.length; i++) (i, views[i])]..sort((a, b) {
      final byTime = (b.$2.last?.at ?? epoch).compareTo(a.$2.last?.at ?? epoch);
      return byTime != 0 ? byTime : a.$1.compareTo(b.$1);
    });
  return List.unmodifiable([for (final (_, v) in ordered) v]);
}

/// Why the last [AppStore.start] ended in neither a session nor "not
/// enrolled": something this device keeps would not open (CANT-222).
@immutable
final class StartFailure {
  const StartFailure(this.name, {this.wipeOwed = false});

  /// The error's type name, as the transport names a failed journal write.
  /// Never its message: a `SqliteException` prints its statement's parameters.
  final String name;

  /// A re-enrollment stored its credential and the journal the previous one
  /// left has not been wiped. No session starts until it has been.
  final bool wipeOwed;
}

/// Wipes the journal in a directory. The default is [wipeJournalFile]; a test
/// passes one that throws.
typedef JournalWipe = Future<void> Function(String directory);

/// Opens `catenary.db`'s journal, wipes it and closes it: the journal's
/// tables, and never the credential beside them or the outbox's file.
Future<void> wipeJournalFile(String directory) async {
  final journal = SqliteJournal.open('$directory/$journalFileName');
  try {
    await journal.wipe();
  } finally {
    journal.close();
  }
}

/// The store the widgets listen to. Built over the platform's seams
/// (store/platform.dart builds the shipped ones), started once with [start],
/// and ended with [dispose].
///
/// Before [start] has found an enrolled device, [enrolled] is false and
/// everything else is empty: there is no fixture corpus behind it.
final class AppStore extends ChangeNotifier {
  /// [now] is wall-clock ms, which the banner's countdown is measured against.
  AppStore(this._seams, [this._now = systemClock, this._wipe = wipeJournalFile, this._pick, this._recorder, this._voiceEnabled = voiceSendEnabled]);

  final SessionSeams _seams;
  final Clock _now;
  final JournalWipe _wipe;
  final ImagePick? _pick;
  final VoiceRecorder? _recorder;
  final bool _voiceEnabled;

  /// Run for every session that starts, which is how push registers it
  /// (store/push.dart). Null where there is no push.
  void Function(Session session, SessionSeams seams)? onSession;

  /// Run with a conversation's id when it is opened: its notification is done
  /// with (store/push.dart). Null where there is no push.
  void Function(String conversationId)? onOpened;

  /// Run with a conversation's id when a page shows it read, here or on another
  /// device: its notification is done with too (store/push.dart).
  void Function(String conversationId)? onRead;

  ReadMarks? _reads;
  var _readsDirty = false;

  /// Whether the app is resumed, as [setFront] last said. Not in front until
  /// it is said.
  var _front = false;

  /// The conversation a tapped notification asked for, until it is shown.
  String? _requested;

  Session? _session;
  Projection _projection = emptyProjection;
  List<OutboxItem> _outbox = const [];
  final _typing = <String, List<String>>{};
  bool? _online;
  List<ConversationView> _conversations = const [];
  ConnectionView _connection = const ConnectionView(kind: ConnectionKind.reconnecting);
  var _offs = <void Function()>[];
  Timer? _ticker;
  var _disposed = false;

  StartFailure? _startFailure;

  final _pictureRetry = ValueNotifier<int>(0);

  /// What tells a push wake the app is open (CANT-412). Taken once a session
  /// runs, and kept across a re-enrollment, until the store is disposed.
  ForegroundHold? _foreground;

  /// The conversation this account had open when the app last ran, read at
  /// [start] and consumed once by [takeRestore] (CANT-370).
  String? _remembered;

  /// Whether this device holds an address and a credential, and a session is
  /// running on them. False is the caller's cue for the enrollment screen,
  /// but only once [startFailure] has been asked and is null.
  bool get enrolled => _session != null;

  /// Set when the last [start] could not open what this device keeps. ASK
  /// THIS BEFORE [enrolled]: a device whose stores will not open has no
  /// session either, and showing it the enrollment form would spend a token
  /// against files that still cannot be opened.
  StartFailure? get startFailure => _startFailure;

  /// Rooms and directs, most recent first.
  List<ConversationView> get conversations => _conversations;

  /// The conversation with this id as it stands now, or null once the journal
  /// no longer holds it.
  ConversationView? conversation(String id) => _conversations.where((c) => c.id == id).firstOrNull;

  ConnectionView get connection => _connection;

  /// The conversation to reopen on a cold start, ONCE: the id the app last
  /// recorded as open for this account, if the list holds it now, and null
  /// otherwise. Either way the remembered id is spent, so a conversation that
  /// reaches the list later never pulls the reader out of the rail. The
  /// journal is on the device, so the list a cold start reads is already the
  /// list it had; the web's "wait for the page" case does not arise.
  String? takeRestore() {
    // A tapped notification outranks what was open last time.
    final asked = takeRequested();
    if (asked != null) {
      _remembered = null;
      return asked;
    }
    final id = _remembered;
    _remembered = null;
    return id != null && conversation(id) != null ? id : null;
  }

  /// A notification for [conversationId] was tapped (CANT-53). The shell is
  /// told, and a running session catches up: what the notification announced
  /// was fetched by another isolate, which this one has not read.
  void requestOpen(String conversationId) {
    _requested = conversationId;
    _session?.transport.catchUp();
    notifyListeners();
  }

  /// A wake reached the open app (CANT-412): catch up now, in case the socket
  /// has not said so.
  void catchUp() => _session?.transport.catchUp();

  /// The requested conversation, once, and only when the list holds it: one
  /// this device has not heard of yet stays requested until it arrives.
  String? takeRequested() {
    final id = _requested;
    if (id == null || conversation(id) == null) return null;
    _requested = null;
    return id;
  }

  /// Records which conversation is open, or none ([conversationId] null), for
  /// the next cold start. A no-op without a session.
  void rememberOpen(String? conversationId) {
    if (conversationId != null) onOpened?.call(conversationId);
    final session = _session;
    if (session == null) return;
    _remembered = null;
    writeOpenConversation(_seams.directory, session.credential.userId, conversationId);
  }

  /// The enrolled person's two letters for the rail's header: the server's
  /// when it sent them, derived from the name otherwise, and empty until
  /// their own `User` record is held.
  String get myInitials {
    final user = _projection.users[_session?.credential.userId];
    return user == null ? '' : user.initials ?? initials(user.name);
  }

  /// The enrolled person's display name, or empty until their own `User`
  /// record is held.
  String get myName => _projection.users[_session?.credential.userId]?.name ?? '';

  /// The account screen's device list, over this session's credential. One per
  /// visit, which the screen disposes of. Null without a session.
  AccountDevices? accountDevices() {
    final session = _session;
    return session == null ? null : AccountDevices(session.devices, session.credential.deviceId);
  }

  /// The picture at [servedUrl], a wire `url` or `image_url` as it arrived,
  /// from the cache or fetched with this device's credential (CANT-465).
  /// [onProgress] hears a download's bytes; a cached picture has none. Never
  /// throws, and is [PictureNotLoaded] without a session.
  Future<PictureLoad> loadPicture(String servedUrl, {bool thumb = false, PictureProgress? onProgress}) async =>
      await _session?.pictures.load(servedUrl, thumb: thumb, onProgress: onProgress) ?? const PictureNotLoaded();

  /// What [loadPicture] returned would not decode: it is dropped and not
  /// fetched again.
  Future<void> forgetPicture(String servedUrl, {bool thumb = false}) async => _session?.pictures.forget(servedUrl, thumb: thumb);

  /// Whether the network has reported it is gone.
  bool get picturesOffline => _online == false;

  /// A person pressed RETRY on a picture: the next [loadPicture] of it goes to
  /// the server, whatever failed it before. Nothing calls this by itself.
  Future<void> retryPicture(String servedUrl, {bool thumb = false}) async => _session?.pictures.retry(servedUrl, thumb: thumb);

  /// Changes when a picture that was not loaded is worth asking for again:
  /// connectivity returned, a conversation was reopened, or the access token a
  /// picture was refused with has been replaced. A widget showing a blurhash
  /// calls [loadPicture] again then, and at no other time on its own.
  Listenable get pictureRetry => _pictureRetry;

  /// Which session's pictures these are, for an image cache's key: it changes
  /// with every session, so nothing decoded under one is found under another.
  Object? get pictureScope => _session?.pictures;

  /// The four above, as the picture widgets take them.
  late final PictureSource pictureSource = _StorePictures(this);

  void _askPicturesAgain() {
    if (_disposed) return;
    _session?.pictures.retryFailed();
    _pictureRetry.value++;
  }

  /// Reads the address and the credential and, with both, starts a session and
  /// projects it. Completes true when one is running and false otherwise:
  /// when this device is not enrolled, in which case nothing was constructed,
  /// or when something it keeps would not open, in which case [startFailure]
  /// says so. It does not throw for either, and deletes nothing. Calling it
  /// again ends the running session first: the restart a re-enrollment needs,
  /// and the second attempt TRY AGAIN makes.
  Future<bool> start() async {
    _detach();
    final replacing = _session;
    _session = null;
    _remembered = null;
    final SessionStart started;
    try {
      // A wipe a re-enrollment could not make is paid first, and no session
      // starts until it is: the new credential never runs over the journal
      // the previous one left.
      if (_startFailure?.wipeOwed ?? false) {
        replacing?.end();
        try {
          await _wipe(_seams.directory);
        } on Object catch (e) {
          if (_disposed) return false;
          _startFailure = StartFailure('${e.runtimeType}', wipeOwed: true);
          notifyListeners();
          return false;
        }
      }
      started = await startSession(_seams, replacing: replacing, onOutbox: _onOutbox);
    } on Object catch (e) {
      // `startSession` closed whatever it had opened before it threw.
      if (_disposed) return false;
      _empty();
      _startFailure = StartFailure('${e.runtimeType}');
      notifyListeners();
      return false;
    }
    final session = switch (started) {
      NotEnrolled() => null,
      SessionRunning(:final session) => session,
    };
    if (_disposed) {
      session?.end();
      return false;
    }
    _startFailure = null;
    if (session == null) {
      _empty();
      notifyListeners();
      return false;
    }
    _typing.clear();
    _session = session;
    _foreground ??= ForegroundHold(_seams.directory, _seams.lifecycle, onScreen: _seams.onScreen());
    _remembered = readOpenConversation(_seams.directory, session.credential.userId);
    final transport = session.transport;
    // BEFORE anything else that subscribes and may call `catchUp()`: a visit
    // settles on a catch-up, and it must see each one begin and complete.
    final reads = ReadMarks(
      transport: transport,
      me: session.credential.userId,
      front: _front,
      now: _now,
      logger: _seams.logger ?? const SilentLogger(),
    );
    _reads = reads;
    reads.onChange(_readsChanged);
    // Once per session, after the first completed catch-up (CANT-254 ruling 3,
    // B). A failure is quiet; the next launch asks again.
    final ensure = EnsureSelfOnce(
      holdsSelf: () => _projection.conversations.any((c) => c.kind == wire.ConversationKind.self),
      request: () async => await session.conversations.ensureSelf() is Started,
      afterCreated: () {
        if (_session == session && !_disposed) transport.catchUp();
      },
    );
    // THE DEVICE SAYS WHAT IT IS, once per session (CANT-365 ruling 2), so an
    // upgrade changes its row. Sent on the first `ready`, so a launch with no
    // network reports when it gets one. Nobody asked for it: a failure is
    // quiet, and the next launch reports again.
    var report = _seams.selfReport;
    _offs = [
      transport.onApply((applied) {
        _projection = projectApplied(_projection, applied);
        _show();
        if (applied.source == AppliedSource.page) {
          for (final c in applied.conversations) {
            if (c.firstUnreadSeq == null) onRead?.call(c.id);
          }
        }
      }),
      transport.subscribe((s) {
        // A refresh changes the status, whoever asked for it.
        if (session.pictures.pairMoved()) _pictureRetry.value++;
        ensure.observe(ready: s.ready, caughtUp: s.caughtUp);
        final self = report;
        if (self != null && s.ready) {
          report = null;
          unawaited(session.devices.report(session.credential.deviceId, kind: self.kind, client: self.client));
        }
        _showStatus();
      }),
      // The server's list, verbatim: the order is the order they started.
      transport.onTyping((f) {
        _typing[f.conversationId] = List.of(f.userIds);
        _show();
      }),
      _seams.lifecycle.subscribe((e) {
        // A wake may have sent or failed what was queued (CANT-411), and an
        // outbox that does not hold the drain lock reads only when asked.
        if (e == LifecycleEvent.visible) unawaited(session.outbox.refresh());
        if (e != LifecycleEvent.online && e != LifecycleEvent.offline) return;
        _online = e == LifecycleEvent.online;
        if (_online!) _askPicturesAgain();
        _showStatus();
      }),
    ];
    // Subscribed first, read second, so nothing applied in between is missed.
    _projection = project(transport.snapshot());
    _outbox = session.outbox.view();
    // The countdown the banner reads moves between status changes, so the
    // status is read again once a second while a dial is being waited for.
    // The status only: no thread is rebuilt for a second going by.
    _ticker = Timer.periodic(const Duration(seconds: 1), (_) {
      if (_connection.kind == ConnectionKind.reconnecting) _showStatus();
    });
    _show();
    onSession?.call(session, _seams);
    return true;
  }

  /// A thread was opened: a new visit, unless it is the one already open.
  Future<void> openThread(String conversationId) async {
    _askPicturesAgain();
    _reads?.open(conversationId);
  }

  /// Back to the list. Covering the thread is not this ([setThreadShown]).
  Future<void> leaveThread() async => _reads?.leave();

  /// Whether the open thread's route is the current one.
  Future<void> setThreadShown(bool shown) async => _reads?.setShown(shown);

  /// Whether the app is resumed.
  Future<void> setFront(bool front) async {
    _front = front;
    _reads?.setFront(front);
  }

  /// The ids of the messages whose bottom edge is in the open thread's
  /// viewport. Replaces what was last reported.
  Future<void> setVisible(Iterable<String> messageIds) async => _reads?.setVisible(messageIds);

  // `ReadMarks` can say so from inside a call a widget is making, so the views
  // are rebuilt after it, once however many times it spoke.
  void _readsChanged() {
    if (_readsDirty) return;
    _readsDirty = true;
    scheduleMicrotask(() {
      _readsDirty = false;
      _show();
    });
  }

  ReadState _readState(ReadMarks reads, String conversationId) {
    final rule = reads.rule(conversationId);
    return ReadState(
      badge: reads.badge(conversationId),
      rule: rule == null ? null : ThreadRule(before: rule.before, count: rule.count),
    );
  }

  /// The composer's send: the text becomes an outbox entry in [conversationId],
  /// whether or not a session is ready (`Outbox.compose`). Completes once the
  /// entry is stored, not once the server has acked it, and the thread shows
  /// it as queued until the outbox says otherwise. Blank text with no [image]
  /// is not a message. [image], one picked file, rides in the same entry; the
  /// outbox refuses it when there is no ready session, which is [AttachRefused]
  /// here and writes nothing. Throws when the device is not enrolled.
  ///
  /// [link] is a preview [previewLink] returned: its single-use handle rides in
  /// the same entry as the link attachment (CANT-363), through this one compose
  /// path. A preview this store did not mint, or whose handle was spent, sends
  /// as plain text: the message never claims a card the server will not bind.
  Future<void> send(String conversationId, String text, {PickedImage? image, LinkPreviewView? link}) async {
    final trimmed = text.trim();
    if (trimmed.isEmpty && image == null) return;
    final handle = link == null ? null : _handles[link];
    try {
      await _running.outbox.compose(OutboxDraft(
        conversationId: conversationId,
        text: trimmed.isEmpty ? null : trimmed,
        attachments: [
          if (image != null) OutboundAttachmentDraft(kind: 'image', source: MediaFile(image.path), filename: image.name),
          if (handle != null) OutboundAttachmentDraft.link(handle),
        ],
      ));
    } on ComposeRefused catch (e) {
      // Nothing was written and the chip is still on screen: its handle stays.
      throw AttachRefused(e.message);
    }
    // Composed: the handle is spent (single-use), whatever else happens next.
    if (link != null) _handles.remove(link);
    // The outbox has copied the bytes; a pasted file's staging is spent.
    if (image != null) await releaseStaged(image);
  }

  // The handles of the previews [previewLink] has returned, by the view the
  // composer holds (identity). A handle is single-use and uploader-bound.
  final Map<LinkPreviewView, String> _handles = Map.identity();

  /// The composer's chip: asks the server for [url]'s preview. Null for every
  /// failure, because the server gives no reason and the draft just sends as
  /// text. Throws when the device is not enrolled.
  Future<LinkPreviewView?> previewLink(String url) async {
    final r = await _running.linkPreviews.fetch(url);
    if (r is! PreviewReady) return null;
    final view = linkPreviewView(r.preview);
    // One chip is held at a time: the earlier preview was edited away or
    // dismissed, and its handle with it.
    _handles
      ..clear()
      ..[view] = r.handle;
    return view;
  }

  /// Whether ADD may be offered: the outbox's own predicate for "a picked file
  /// would be accepted now" (`Outbox.canAttachFile`: a ready session, not
  /// terminal), and a picker to open. Never a second condition of the
  /// connection's.
  bool get canAttach => _pick != null && (_session?.outbox.canAttachFile ?? false);

  /// ADD: opens the photo picker and checks what came back BEFORE anything is
  /// composed (CANT-247 ruling 1 → B). The type is read from the file's first
  /// bytes, never its name, and the size against the server's image cap; the
  /// server's 415 and 413 stay the authority and are mapped to the same words.
  /// Null when the person backed out. A refusal writes nothing.
  Future<PickOutcome?> pickImage() async {
    final pick = _pick;
    if (pick == null) return null;
    final PickedImage? picked;
    try {
      picked = await pick();
    } on Object {
      return const PickRefused("Couldn't open the photo picker.");
    }
    if (picked == null) return null;
    return _precheck(picked);
  }

  /// Paste: the clipboard's images (the keyboard's content insertion) through
  /// the SAME gate as the picker. Several at once are refused whole with
  /// [oneImageMessage]; nothing is written for a refusal. Paste is only wired
  /// while [canAttach], the picker's own gate. The bytes are staged in a temporary
  /// file the outbox then copies at compose, like a picked one.
  Future<PickOutcome> pasteImages(List<PastedImage> images) async {
    if (images.length > 1) return PickRefused(oneImageMessage, kind: '${images.length} FILES');
    if (images.isEmpty) return const PickRefused("Couldn't read that file.");
    final image = images.single;
    final File file;
    try {
      final dir = await Directory.systemTemp.createTemp('catenary-paste-');
      file = File('${dir.path}/${image.name}');
      await file.writeAsBytes(image.bytes);
    } on Object {
      return const PickRefused("Couldn't read that file.");
    }
    final outcome = await _precheck(PickedImage(path: file.path, name: image.name));
    if (outcome is PickRefused) {
      await _deleteStaged(file.path, force: true);
    } else {
      _staged.add(file.path);
    }
    return outcome;
  }

  // Paths of the temporary files [pasteImages] staged and still owns.
  final _staged = <String>{};

  Future<void> _deleteStaged(String path, {bool force = false}) async {
    if (!force && !_staged.remove(path)) return;
    try {
      await File(path).parent.delete(recursive: true);
    } on Object {
      // A temporary directory the system will clear anyway.
    }
  }

  /// Deletes the temporary file a paste staged, once the composer no longer
  /// holds it (chip cleared or replaced). A no-op for a picked file, which is
  /// the platform's and never ours to delete.
  Future<void> releaseStaged(PickedImage image) => _deleteStaged(image.path);

  Future<PickOutcome> _precheck(PickedImage picked) async {
    final Uint8List head;
    final int length;
    try {
      final file = File(picked.path);
      length = await file.length();
      final chunks = await file.openRead(0, imageSniffBytes).toList();
      head = Uint8List.fromList([for (final c in chunks) ...c]);
    } on Object {
      return const PickRefused("Couldn't read that file.");
    }
    final refusal = imageRefusal(checkImage(head, length));
    if (refusal == null) return Picked(picked);
    final dot = picked.name.lastIndexOf('.');
    return PickRefused(refusal, fileName: picked.name, kind: dot < 0 || dot == picked.name.length - 1 ? null : picked.name.substring(dot + 1).toUpperCase());
  }

  /// Whether REC may be offered: the voice gate ([voiceSendEnabled]) is on and
  /// there is a recorder. Off, REC is drawn disabled and nothing here is
  /// reachable from the screen.
  bool get canRecord => _voiceEnabled && _recorder != null;

  /// REC: starts the platform recorder. A refused microphone permission is a
  /// message and nothing is recording. Needs no session: a recording made
  /// offline is held with its media and sent on reconnect.
  Future<RecordStart> startRecording() async {
    final recorder = _recorder;
    if (!_voiceEnabled || recorder == null) return const RecordRefused(recorderUnavailable);
    try {
      return await recorder.start() ? const RecordingStarted() : const RecordRefused(microphoneDenied);
    } on Object {
      return const RecordRefused(recorderUnavailable);
    }
  }

  /// ✕ on a recording: stops it and keeps nothing.
  Future<void> cancelRecording() async {
    try {
      await _recorder?.cancel();
    } on Object {
      // Nothing was recording, or the platform already let go of it.
    }
  }

  /// SEND on a recording: stops the recorder and composes the file as a `voice`
  /// attachment in [conversationId], with the recorder's own `durationMs` and
  /// nothing else measured, and the bytes as they were recorded. The outbox
  /// copies them at compose, so the temporary file is removed after. A
  /// refusal (a terminal client) is [AttachRefused] and writes nothing.
  Future<void> sendRecording(String conversationId) async {
    final recorder = _recorder;
    if (!_voiceEnabled || recorder == null) return;
    final RecordedVoice? voice;
    try {
      voice = await recorder.stop();
    } on Object {
      throw const AttachRefused(recorderUnavailable);
    }
    if (voice == null) return;
    try {
      await _running.outbox.compose(OutboxDraft(
        conversationId: conversationId,
        attachments: [OutboundAttachmentDraft(kind: 'voice', source: MediaFile(voice.path), durationMs: voice.durationMs)],
      ));
    } on ComposeRefused catch (e) {
      throw AttachRefused(e.message);
    } finally {
      try {
        File(voice.path).deleteSync();
      } on Object {
        // The platform's cache is its own to clean.
      }
    }
  }

  /// RETRY on a failed message: `Outbox.retry`, under the same `client_id`.
  /// The message's `ThreadMessage.id` is that id for an outbox row.
  Future<void> retry(String clientId) async => _running.outbox.retry(clientId);

  /// DELETE on a failed message: `Outbox.discard`, which removes this device's
  /// copy and nothing the server holds. True when an entry was removed.
  Future<bool> discard(String clientId) async => _running.outbox.discard(clientId);

  /// The banner's RETRY: `Transport.retryNow`, which dials now instead of
  /// waiting out the backoff. The banner follows the transport's own status.
  Future<void> retryNow() async => _running.transport.retryNow();

  /// The roster a person picks from (`GET /users`): active persons other than
  /// you. Null when it could not be had, which the picker says and offers to
  /// try again; an empty list is a roster with nobody else in it.
  Future<List<RosterPerson>?> roster() async {
    final r = await _running.conversations.roster();
    return switch (r) {
      Started(:final value) => [
          for (final e in value) RosterPerson(id: e.id, name: e.name, handle: e.handle, initials: e.initials),
        ],
      _ => null,
    };
  }

  /// A direct with [handle], found or made (`POST /conversations/direct`).
  Future<StartOutcome> startDirect(String handle) async => _started(await _running.conversations.startDirect(handle));

  /// A group of you and [handles] (`POST /conversations`). [requestId] is the
  /// form's own, so asking again after an unreachable answer is a replay.
  Future<StartOutcome> startGroup(String name, List<String> handles, {required String requestId}) async =>
      _started(await _running.conversations.createGroup(name.trim(), handles, requestId: requestId));

  /// THE CONVERSATION COMES BACK THROUGH THE JOURNAL, NOT AROUND IT. The
  /// response names the id; a catch-up is triggered so `/sync` serves the row
  /// (the server draws its metadata marker in the creating transaction), and
  /// the id is waited for there, bounded, so the caller can open what the
  /// journal holds rather than a record this device invented.
  Future<StartOutcome> _started(StartResult<dynamic> r) async {
    switch (r) {
      case Started(:final value):
        final id = (value as wire.Conversation).id;
        final session = _session;
        if (session == null) return const StartUnreachableNow();
        if (conversation(id) == null) {
          session.transport.catchUp();
          await _held(id);
        }
        return StartDone(id, held: conversation(id) != null);
      case StartRefused(:final code):
        return StartRefusedBy(code);
      case StartUnreachable():
        return const StartUnreachableNow();
    }
  }

  /// Completes when [id] is in [conversations], or after [startWait].
  Future<void> _held(String id) {
    final done = Completer<void>();
    late final VoidCallback listener;
    final timer = Timer(startWait, () {
      if (!done.isCompleted) done.complete();
    });
    listener = () {
      if (conversation(id) != null && !done.isCompleted) done.complete();
    };
    addListener(listener);
    return done.future.whenComplete(() {
      timer.cancel();
      removeListener(listener);
    });
  }

  /// How long a start waits for the journal to hold what the server made.
  @visibleForTesting
  Duration startWait = const Duration(seconds: 8);

  Session get _running => _session ?? (throw StateError('store: this device is not enrolled'));

  /// The origin this device's credential belongs to, or null before it is
  /// enrolled. The re-enrollment screen shows it and does not edit it.
  String? get address => _session?.address;

  /// A first enrollment: spends [token] at [typedAddress] (store/enrollment.dart)
  /// and on success starts a session on what came back. [release] is
  /// `kReleaseMode`, passed in so a test can name either.
  Future<EnrollOutcome> enroll({
    required String typedAddress,
    required String token,
    required String deviceName,
    required bool release,
  }) async {
    // Opened inside the catch: a file that will not open is found out here,
    // before any request, and is a text on the form and not a throw.
    final SqliteCredentialStore store;
    try {
      store = openCredentialStore(_seams.directory);
    } on Object {
      return const EnrollFailed(enrollStorageText);
    }
    final EnrollOutcome outcome;
    try {
      outcome = await enrollDeviceAt(
        directory: _seams.directory,
        store: store,
        typedAddress: typedAddress,
        token: token,
        deviceName: deviceName,
        release: release,
        fetch: _seams.fetch,
      );
    } finally {
      store.close();
    }
    // RULING 2 → THE SAME SCREEN AS AT LAUNCH. A session that cannot start
    // on the credential just stored is `startFailure`, which `start` sets
    // and does not throw: the outcome is still `Enrolled`, and the shell
    // draws the failed-start screen in place of the form.
    if (outcome is Enrolled) await start();
    return outcome;
  }

  /// RE-ENROLL on a credential terminal, as the web does it (ruling 3):
  /// `reenrollCredential` replaces the pair, the journal is wiped (a cursor is
  /// a position in the log as the PREVIOUS credential's account could see it,
  /// and the new pair may be another person's), and a new session starts. The
  /// outbox is not touched: its entries are keyed by account. The address is
  /// the one already stored.
  Future<EnrollOutcome> reenroll({required String token, required String deviceName, required bool release}) async {
    final session = _session;
    if (session == null) return const EnrollFailed('This device is not enrolled.');
    final outcome = await enrollDeviceAt(
      directory: _seams.directory,
      store: session.credentials,
      typedAddress: session.address,
      token: token,
      deviceName: deviceName,
      release: release,
      fetch: _seams.fetch,
    );
    if (outcome is Enrolled) {
      // The old session ends first, so no late frame under the old credential
      // can land after the wipe, and it is let go of: until a new one runs
      // this store has no session, and says so.
      _detach();
      session.end();
      _session = null;
      _empty();
      // A re-enrollment erases the pictures, the same account's included
      // (CANT-465). A directory that will not go is emptied, or left unused,
      // when the next session opens it for the new device.
      final cacheDirectory = _seams.cacheDirectory;
      if (cacheDirectory != null) PictureCache.eraseAt(picturesDirectory(cacheDirectory));
      try {
        await _wipe(_seams.directory);
      } on Object catch (e) {
        // The pair is the new one and the journal is the old one. The wipe
        // is owed, and `start` pays it before it starts anything.
        if (!_disposed) {
          _startFailure = StartFailure('${e.runtimeType}', wipeOwed: true);
          notifyListeners();
        }
        return outcome;
      }
      await start();
    }
    return outcome;
  }

  /// What the widgets read when there is no session.
  void _empty() {
    _typing.clear();
    _projection = emptyProjection;
    _outbox = const [];
    _conversations = const [];
    _connection = const ConnectionView(kind: ConnectionKind.reconnecting);
  }

  void _onOutbox(List<OutboxItem> items) {
    _outbox = items;
    if (_session != null) _show();
  }

  /// Rebuilds everything the widgets read, and tells them: for a change to the
  /// journal, the outbox or who is typing.
  void _show() {
    final session = _session;
    if (session == null || _disposed) return;
    _conversations = conversationViews(
      projection: _projection,
      outbox: _outbox,
      me: session.credential.userId,
      secure: addressIsSecure(session.address),
      typing: _typing,
      read: _reads == null ? null : (id) => _readState(_reads!, id),
    );
    _showStatus();
  }

  /// Re-derives the banner, and tells the widgets: for a change to the
  /// transport's status or the network, and for the countdown. The threads
  /// are left as they are, unless a session ending has emptied a typing list.
  void _showStatus() {
    final session = _session;
    if (session == null || _disposed) return;
    final status = session.transport.status();
    // A typing list is a fact about a live session; one that has ended says
    // nothing about who is typing now.
    if (!status.ready && _typing.isNotEmpty) {
      _typing.clear();
      _show();
      return;
    }
    final info = connectionInfo(status, now: _now(), online: _online);
    _connection = ConnectionView(
      kind: info.kind,
      attempt: info.attempt,
      retryIn: info.retryIn,
      synced: info.synced,
      total: info.total,
      // Beside a real total only: "0 rooms pending" before a page has landed
      // would be the same claim a 0 / 0 is.
      roomsPending: info.kind == ConnectionKind.resyncing && info.total != null ? roomsPending(_projection) : null,
      // What is waiting to go: entries the outbox will still send. A failed
      // one is not waiting; it is asking to be retried or deleted.
      queued: info.kind == ConnectionKind.offline
          ? _outbox.where((i) => i.state == OutboxState.queued || i.state == OutboxState.sending).length
          : null,
      terminal: info.terminal,
      journalError: info.journalError,
    );
    notifyListeners();
  }

  void _detach() {
    _ticker?.cancel();
    _ticker = null;
    for (final off in _offs) {
      off();
    }
    _offs = [];
    _reads?.dispose();
    _reads = null;
  }

  /// Stops listening and ends the session: the transport stops, the outbox
  /// detaches and every file closes.
  @override
  void dispose() {
    _disposed = true;
    _recorder?.dispose().ignore();
    _foreground?.close();
    _foreground = null;
    _detach();
    _session?.end();
    _session = null;
    _pictureRetry.dispose();
    super.dispose();
  }
}

final class _StorePictures implements PictureSource {
  _StorePictures(this._store);

  final AppStore _store;

  @override
  bool holds(String url) => _store._session?.pictures.holds(url) ?? false;

  @override
  Future<PictureLoad> load(String url, {PictureProgress? onProgress}) => _store.loadPicture(url, onProgress: onProgress);

  @override
  Future<void> forget(String url) => _store.forgetPicture(url);

  @override
  bool get offline => _store.picturesOffline;

  @override
  Future<void> retryPicture(String url) => _store.retryPicture(url);

  @override
  Listenable get retry => _store.pictureRetry;

  @override
  Object? get scope => _store.pictureScope;
}
