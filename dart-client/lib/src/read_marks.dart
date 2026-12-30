/// What this device has read (CANT-455): seeing, settling and the send
/// bookkeeping over the pure rule (read_rule.dart), for one transport.
///
/// THE APP REPORTS what is on screen — [ReadMarks.open], [ReadMarks.leave],
/// [ReadMarks.setShown], [ReadMarks.setFront], [ReadMarks.setVisible] — and
/// READS BACK [ReadMarks.badge] and [ReadMarks.rule]. It never sends a `read`
/// itself.
///
/// schema/vectors/read-mark.json defines the behaviour. Everything here is in
/// memory (CANT-450 ruling 4): a mark not sent is gone with the process.
///
/// ONE PER SESSION. A wipe of the journal clears it (rule 9); another account
/// is another transport and another of these.
library;

import 'package:catenary_wire/catenary_wire.dart';

import 'io_seams.dart';
import 'journal.dart';
import 'read_rule.dart';
import 'seams.dart';
import 'status.dart';
import 'transport.dart';

/// One conversation's mark: the highest `up_to_seq` reached, when a `read` last
/// went, and the timer of one held back by the send gap.
final class _Mark {
  int? reached;
  int? sentAt;
  Object? pending;

  /// The value a `read` has already carried during the catch-up now in flight.
  int? sentInCatchUp;
}

/// From `open` until `leave`.
final class _Visit {
  _Visit(this.conversationId);

  final Uuid conversationId;
  var shown = true;

  /// Open, shown and in front, as last judged.
  var onScreen = false;
  var settled = false;

  /// A catch-up asked for since the visit last stopped being settled, and one
  /// still to be asked for because the token was refused then.
  var asked = false;
  var owed = false;

  /// The ids last reported visible, when each unbroken sight of one began, and
  /// those that have had their second.
  Set<Uuid> visible = const {};
  final since = <Uuid, int>{};
  final seen = <Uuid>{};
  Object? dwell;
  NewRule? rule;
}

final class ReadMarks {
  /// [me] is the session credential's `userId`. Construct it BEFORE anything
  /// else subscribes to [transport] that may call `catchUp()` from a status
  /// listener, and tell it at once if the app is not in front.
  ReadMarks({
    required Transport transport,
    required Uuid me,
    bool front = true,
    Clock? now,
    Timers? timers,
    Logger? logger,
  })  : _t = transport,
        _me = me,
        _front = front,
        _now = now ?? systemClock,
        _timers = timers ?? const SystemTimers(),
        _log = logger ?? const StderrLogger() {
    final s = transport.status();
    _caughtUp = s.caughtUp;
    _session = s.ready ? s.sessionId : null;
    final snapshot = transport.snapshot();
    _hold(snapshot.conversations, snapshot.messages);
    _offStatus = transport.subscribe(_onStatus);
    _offApply = transport.onApply(_onApply);
  }

  final Transport _t;
  final Uuid _me;
  final Clock _now;
  final Timers _timers;
  final Logger _log;
  late final void Function() _offStatus;
  late final void Function() _offApply;

  final _records = <Uuid, Conversation>{};
  final _held = <Uuid, HeldSeqs>{};
  final _seqOf = <Uuid, ({Uuid conversationId, int seq})>{};
  final _marks = <Uuid, _Mark>{};
  final _listeners = <void Function()>{};
  _Visit? _visit;
  bool _front;
  var _caughtUp = true;
  String? _session;

  /// Inside this object's own `catchUp()`, whose status notification is not
  /// news to it.
  var _asking = false;
  var _changed = false;
  var _disposed = false;

  // --- what the app reads ------------------------------------------------------

  /// The unread messages of [conversationId]. A rail draws none on the row
  /// whose thread is on screen; that is the rail's to do.
  int badge(Uuid conversationId) {
    final record = _records[conversationId];
    if (record == null) return 0;
    final held = _held[conversationId] ?? const {};
    return unreadCount(firstUnread(record, held, _me), _marks[conversationId]?.reached, held, _me);
  }

  /// The "N NEW" rule of the open conversation; null for any other.
  NewRule? rule(Uuid conversationId) => _visit?.conversationId == conversationId ? _visit!.rule : null;

  /// Called when a [badge] or a [rule] may have changed — possibly from inside
  /// one of the calls below. Returns the unsubscribe.
  void Function() onChange(void Function() fn) {
    _listeners.add(fn);
    return () => _listeners.remove(fn);
  }

  // --- what the app reports ----------------------------------------------------

  /// A conversation was chosen: a new visit, its thread shown, nothing visible
  /// until [setVisible]. Leaves any other; the one already open stays as it is.
  void open(Uuid conversationId) {
    if (_disposed || _visit?.conversationId == conversationId) return;
    _end();
    _visit = _Visit(conversationId);
    _changed = true;
    _drawRule();
    _surface();
    _publish();
  }

  /// Another view is not this: only choosing no conversation, or the app's
  /// Back, ends a visit.
  void leave() {
    if (_disposed) return;
    _end();
    _publish();
  }

  /// Whether the thread is rendered: the app's thread route is current.
  void setShown(bool shown) {
    final v = _visit;
    if (_disposed || v == null || v.shown == shown) return;
    v.shown = shown;
    _surface();
    _publish();
  }

  /// Whether the app is in front: its lifecycle is resumed.
  void setFront(bool front) {
    if (_disposed || _front == front) return;
    _front = front;
    _surface();
    _publish();
  }

  /// REPLACES the set of messages whose bottom edge is in the open thread's
  /// viewport, by `Message.id`. An id that is no held message — an outbox
  /// entry's `client_id` — is never seen. It is the scroll position only: it
  /// says nothing about front or shown.
  void setVisible(Iterable<Uuid> messageIds) {
    final v = _visit;
    if (_disposed || v == null) return;
    v.visible = messageIds.toSet();
    _retime();
    _publish();
  }

  /// Unsubscribes and drops every timer. Nothing is sent.
  void dispose() {
    if (_disposed) return;
    _disposed = true;
    _offStatus();
    _offApply();
    _timers.clearTimeout(_visit?.dwell);
    for (final m in _marks.values) {
      _timers.clearTimeout(m.pending);
    }
    _listeners.clear();
  }

  // --- the journal -------------------------------------------------------------

  void _hold(Iterable<Conversation> conversations, Iterable<Message> messages) {
    for (final c in conversations) {
      _records[c.id] = c;
    }
    for (final m in messages) {
      (_held[m.conversationId] ??= {})[m.seq] = m.authorId;
      _seqOf[m.id] = (conversationId: m.conversationId, seq: m.seq);
    }
  }

  void _onApply(Applied a) {
    if (a.wiped) _wipe();
    if (!a.wiped && a.conversations.isEmpty && a.messages.isEmpty) return;
    _hold(a.conversations, a.messages);
    _changed = true;
    _drawRule();
    _takeMark();
    _publish();
  }

  /// Rule 9. The visit and what is visible in it are the app's, and stay.
  void _wipe() {
    _records.clear();
    _held.clear();
    _seqOf.clear();
    for (final m in _marks.values) {
      _timers.clearTimeout(m.pending);
      m
        ..pending = null
        ..sentInCatchUp = null
        ..reached = null;
    }
    final v = _visit;
    if (v != null) {
      v
        ..rule = null
        ..seen.clear()
        ..since.clear();
      _retime();
    }
  }

  // --- the visit ---------------------------------------------------------------

  void _end() {
    final v = _visit;
    if (v == null) return;
    _visit = null;
    _changed = true;
    _timers.clearTimeout(v.dwell);
    // A value held back by the send gap goes at once.
    final m = _marks[v.conversationId];
    if (m?.pending != null) {
      _timers.clearTimeout(m!.pending);
      m.pending = null;
      if (_t.status().ready) _send(v.conversationId);
    }
  }

  /// Open, shown or front changed.
  void _surface() {
    final v = _visit;
    if (v != null) {
      final onScreen = v.shown && _front;
      final came = onScreen && !v.onScreen;
      v.onScreen = onScreen;
      if (came) _unsettle(v);
    }
    _retime();
  }

  /// Rule 5: not settled until a catch-up asked for from now completes.
  void _unsettle(_Visit v) {
    v
      ..settled = false
      ..asked = false;
    _drawRule();
    _ask(v);
  }

  void _ask(_Visit v) {
    // AN ASK WHILE THE TOKEN IS REFUSED DOES NOTHING, and the transport may
    // still say it is caught up. So it is owed, and made when that clears.
    if (_t.status().tokenRefused) {
      v.owed = true;
      return;
    }
    v
      ..owed = false
      ..asked = true;
    final asking = _asking;
    _asking = true;
    _t.catchUp();
    _asking = asking;
    _caughtUp = _t.status().caughtUp;
  }

  void _onStatus(TransportStatus s) {
    if (_asking) return;
    final session = s.ready ? s.sessionId : null;
    final readied = session != null && session != _session;
    if (session != _session) {
      // What went on a socket since gone may never have arrived.
      for (final m in _marks.values) {
        m.sentInCatchUp = null;
      }
    }
    _session = session;
    final completed = s.caughtUp && !_caughtUp;
    _caughtUp = s.caughtUp;

    final v = _visit;
    // A completion reported with a new session, or with the refusal clearing,
    // answers an ask made before either: it is judged before this one asks.
    if (readied && v != null) {
      v
        ..settled = false
        ..asked = false;
    }
    if (completed && s.ready) _completed();
    if (v != null) {
      if (readied) {
        _unsettle(v);
      } else if (v.owed && !s.tokenRefused) {
        _ask(v);
      }
    }
    _publish();
  }

  /// A catch-up completed with a session ready: the visit that asked for one
  /// settles (rule 5), and every mark the server does not hold goes (rule 7).
  void _completed() {
    final v = _visit;
    if (v != null && !v.settled && v.asked) {
      // The rule is frozen and the mark taken BEFORE the visit is settled, so
      // that the one pass below is all that sends.
      _drawRule();
      _takeMark();
      v.settled = true;
    }
    // ONE COMPLETED CATCH-UP SENDS A MARK ONCE (rule 7): not again where a
    // page of it advanced the mark in a settled visit, which sent it at once.
    for (final MapEntry(key: id, value: m) in _marks.entries.toList()) {
      if (m.sentInCatchUp != m.reached) _request(id);
      m.sentInCatchUp = null;
    }
  }

  void _drawRule() {
    final v = _visit;
    if (v == null || v.settled) return;
    final record = _records[v.conversationId];
    if (record == null) return;
    final held = _held[v.conversationId] ?? const {};
    final drawn = newRuleOver(firstUnread(record, held, _me), held, _me);
    if (drawn == null || drawn == v.rule) return;
    v.rule = drawn;
    _changed = true;
  }

  // --- seeing ------------------------------------------------------------------

  /// Starts and breaks each message's second, and arms the timer of the first
  /// to be up.
  void _retime() {
    final v = _visit;
    if (v == null) return;
    _timers.clearTimeout(v.dwell);
    v.dwell = null;
    if (!v.onScreen) {
      v.since.clear();
      return;
    }
    final now = _now();
    v.since.removeWhere((id, _) => !v.visible.contains(id));
    for (final id in v.visible) {
      if (v.seen.contains(id)) continue;
      final since = v.since[id];
      // A clock set back starts the second again rather than stretching it.
      if (since == null || since > now) v.since[id] = now;
    }
    if (v.since.isEmpty) return;
    final first = v.since.values.reduce((a, b) => a < b ? a : b);
    v.dwell = _timers.setTimeout(_dwelt, first + readDwellMs - now);
  }

  /// Every message whose second is up is seen together, and the mark is taken
  /// once, over the highest.
  void _dwelt() {
    final v = _visit;
    if (v == null) return;
    final now = _now();
    final up = [
      for (final MapEntry(:key, :value) in v.since.entries)
        if (now - value >= readDwellMs) key,
    ];
    v.seen.addAll(up);
    up.forEach(v.since.remove);
    _takeMark();
    _retime();
    _publish();
  }

  void _takeMark() {
    final v = _visit;
    if (v == null) return;
    final id = v.conversationId;
    final record = _records[id];
    if (record == null) return;
    int? highest;
    for (final seen in v.seen) {
      final at = _seqOf[seen];
      if (at != null && at.conversationId == id && (highest == null || at.seq > highest)) highest = at.seq;
    }
    final mark = nextMark(
      record: record,
      held: _held[id] ?? const {},
      me: _me,
      highestSeen: highest,
      reached: _marks[id]?.reached,
    );
    if (mark == null) return;
    (_marks[id] ??= _Mark()).reached = mark;
    _changed = true;
    if (v.settled) _request(id);
  }

  // --- sending -----------------------------------------------------------------

  /// No `read` with no session ready, or while the open visit is not settled.
  bool _maySend() => _t.status().ready && (_visit?.settled ?? true);

  /// Sends the mark now, or when the send gap is up; one is held back at most,
  /// and it carries whatever has been reached by then.
  void _request(Uuid id) {
    final m = _marks[id];
    if (m == null || m.pending != null || !_maySend()) return;
    final sentAt = m.sentAt;
    final since = sentAt == null ? null : _now() - sentAt;
    if (since == null || since < 0 || since >= readSendGapMs) {
      _send(id);
      return;
    }
    m.pending = _timers.setTimeout(() {
      m.pending = null;
      if (_maySend()) _send(id);
    }, readSendGapMs - since);
  }

  /// Hands the transport a `read`, if the record still shows the server does
  /// not hold the mark.
  void _send(Uuid id) {
    final m = _marks[id];
    final record = _records[id];
    final reached = m?.reached;
    if (m == null || record == null || reached == null) return;
    final first = firstUnread(record, _held[id] ?? const {}, _me);
    if (first == null || first > reached) return;
    m
      ..sentAt = _now()
      ..sentInCatchUp = _caughtUp ? null : reached;
    _t.read(ClientRead(conversationId: id, upToSeq: reached));
    _log.info('read sent', {'conversation_id': id, 'up_to_seq': reached});
  }

  void _publish() {
    if (!_changed || _disposed) return;
    _changed = false;
    for (final fn in _listeners.toList()) {
      try {
        fn();
      } catch (err) {
        _log.warn('a read-mark listener threw', {'error': '$err'});
      }
    }
  }
}
