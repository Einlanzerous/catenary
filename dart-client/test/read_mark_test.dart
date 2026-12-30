/// The read-mark rule on the Dart client (CANT-455). The first group is the
/// shared table, schema/vectors/read-mark.json (CANT-452), read by the web test
/// as well: every case is run, and nothing there is redefined here. It drives a
/// scripted transport over the real journal rules. The second group is rule 7
/// where no row of the table reaches yet, in the table's own step form, and the
/// third holds the rule over the real transport, where the table's "ask", "completes" and
/// "refused" have to mean what that transport does.
library;

import 'dart:async';
import 'dart:convert';
import 'dart:io';

import 'package:catenary_client/catenary_client.dart';
import 'package:catenary_wire/catenary_wire.dart';
import 'package:test/test.dart';

import 'harness.dart';

final table = (jsonDecode(File('../schema/vectors/read-mark.json').readAsStringSync())['cases'] as List)
    .cast<Map<String, dynamic>>();

final ann = uuid(2);

Uuid idOf(int seq) => uuid(1000 + seq);

Message held(Object? spec) {
  final m = spec as Map<String, dynamic>;
  return message(m['seq'] as int, authorId: m['by'] == 'me' ? me : ann);
}

List<Message> messagesOf(Object? specs) => [for (final m in (specs as List?) ?? const []) held(m)];

Conversation recordOf(Map<String, dynamic> m) =>
    conversation(conv, headSeq: m['head_seq'] as int, firstUnreadSeq: m['first_unread_seq'] as int?);

/// The transport as the table describes it: caught up with nothing asked for,
/// an ask that does nothing while the token is refused, and a journal.
final class ScriptedTransport implements Transport {
  ScriptedTransport({required bool ready}) {
    if (ready) _sessionId = uuid(9000);
  }

  final journal = MemoryJournal();
  final sent = <ClientRead>[];
  var asks = 0;
  var _sessions = 9000;
  String? _sessionId;
  var caughtUp = true;
  var refused = false;
  final _statusFns = <void Function(TransportStatus)>{};
  final _applyFns = <void Function(Applied)>{};

  Future<void> seed(Conversation record, List<Message> messages) =>
      journal.applyPage(page(1, messages: messages, conversations: [record]), Faults.none);

  @override
  TransportStatus status() => TransportStatus(
        terminal: Terminal.not,
        refreshHold: RefreshHold.none,
        tokenRefused: refused,
        nextRefreshAt: null,
        connected: _sessionId != null,
        ready: _sessionId != null,
        sessionId: _sessionId,
        heartbeatIntervalSec: null,
        missedPongLimit: null,
        caughtUp: caughtUp,
        cursor: journal.cursor,
        attempt: 0,
        nextDialAt: null,
        stats: Stats(),
        messages: journal.messageCount,
        wipes: 0,
        headSeqTotal: journal.headSeqTotal,
        journalError: null,
      );

  void _notify() {
    for (final fn in _statusFns.toList()) {
      fn(status());
    }
  }

  void _emit(Applied a) {
    for (final fn in _applyFns.toList()) {
      fn(a);
    }
  }

  void begin() {
    caughtUp = false;
    _notify();
  }

  void complete() {
    if (caughtUp || refused) return;
    caughtUp = true;
    _notify();
  }

  void setReady(bool ready) {
    _sessionId = ready ? uuid(++_sessions) : null;
    if (ready) caughtUp = false;
    _notify();
  }

  void setRefused(bool value) {
    refused = value;
    _notify();
  }

  Future<void> live(List<Message> messages) async => _emit(await journal.applyLive(LiveWrite(messages: messages), Faults.none));

  Future<void> applyPage(Conversation record, List<Message> messages) async =>
      _emit(await journal.applyPage(page(2, messages: messages, conversations: [record]), Faults.none));

  Future<void> wipe() async => _emit(await journal.wipe());

  @override
  void catchUp() {
    if (refused) return;
    asks++;
    begin();
  }

  @override
  void read(ClientRead f) => sent.add(f);

  @override
  void Function() subscribe(void Function(TransportStatus s) fn) {
    _statusFns.add(fn);
    return () => _statusFns.remove(fn);
  }

  @override
  void Function() onApply(void Function(Applied e) fn) {
    _applyFns.add(fn);
    return () => _applyFns.remove(fn);
  }

  @override
  JournalSnapshot snapshot() => journal.snapshot();

  @override
  dynamic noSuchMethod(Invocation invocation) => super.noSuchMethod(invocation);
}

/// Every step key the runner knows: an unknown one fails rather than passing.
const stepKeys = {
  'at', 'open', 'leave', 'shown', 'front', 'visible', 'outbox_visible', 'messages', 'page', //
  'ready', 'refused', 'catching_up', 'caught_up', 'wipe', 'expect',
};

Future<void> run(Map<String, dynamic> c) async {
  final given = c['given'] as Map<String, dynamic>;
  final clock = FakeClock();
  final t = ScriptedTransport(ready: given['ready'] as bool);
  await t.seed(recordOf(given), messagesOf(given['messages']));
  final marks = ReadMarks(transport: t, me: me, now: clock.now, timers: clock, logger: const SilentLogger());
  addTearDown(marks.dispose);

  final start = clock.t;
  for (final (i, raw) in (c['steps'] as List).indexed) {
    final step = raw as Map<String, dynamic>;
    final where = 'step $i $step';
    expect(stepKeys.containsAll(step.keys), isTrue, reason: where);
    await clock.advance(start + (step['at'] as int) - clock.t);
    if (step['open'] == true) marks.open(conv);
    if (step['leave'] == true) marks.leave();
    if (step['shown'] case final bool shown) marks.setShown(shown);
    if (step['front'] case final bool front) marks.setFront(front);
    if (step['visible'] case final List<dynamic> visible) {
      marks.setVisible([for (final seq in visible) idOf(seq as int), if (step['outbox_visible'] == true) uuid(99999)]);
    }
    if (step['messages'] != null) await t.live(messagesOf(step['messages']));
    if (step['page'] case final Map<String, dynamic> p) await t.applyPage(recordOf(p), messagesOf(p['messages']));
    if (step['ready'] case final bool ready) t.setReady(ready);
    if (step['refused'] case final bool refused) t.setRefused(refused);
    if (step['catching_up'] == true) t.begin();
    if (step['caught_up'] == true) t.complete();
    if (step['wipe'] == true) await t.wipe();
    await flush();
    if (step['expect'] case final Map<String, dynamic> want) {
      final rule = want['rule'] as Map<String, dynamic>?;
      expect(marks.badge(conv), want['badge'], reason: 'badge, $where');
      expect(marks.rule(conv), rule == null ? null : NewRule(before: rule['before'] as int, count: rule['count'] as int),
          reason: 'rule, $where');
      expect([for (final f in t.sent) f.upToSeq], want['sent'], reason: 'sent, $where');
      expect(t.sent.every((f) => f.conversationId == conv), isTrue, reason: where);
    }
  }
}

/// A credential layer whose refusal is a switch: what CANT-129 does to the
/// transport's `/sync`s, with no refresh behind it.
final class SwitchCredential implements CredentialSeam {
  var isRefused = false;

  @override
  void attach(CredentialHost host) {}
  @override
  Future<Credential> current() async => Credential(userId: me, deviceId: device, accessToken: token);
  @override
  Future<bool> withholdDial() async => false;
  @override
  Future<bool> withholdSync() async => isRefused;
  @override
  bool get refused => isRefused;
  @override
  String? get refusedMark => isRefused ? token : null;
  @override
  String? get heldToken => null;
  @override
  Future<void> beforeDial() async {}
  @override
  Future<void> refreshIfDue() async {}
  @override
  Future<bool> onSyncUnauthorized(Credential presented) async => false;
  @override
  void answered() {}
  @override
  CredentialStatus status() => const CredentialStatus();
}

/// A rig whose journal holds `conv` with two read messages, its socket ready
/// and its catch-up done, and a `ReadMarks` over it.
Future<(Rig, FakeSocket, ReadMarks, ListLogger)> live({SwitchCredential? credential, bool connect = true}) async {
  final journal = MemoryJournal();
  await journal.applyPage(
    page(2, messages: [message(9), message(10)], conversations: [conversation(conv, headSeq: 10)], users: [user(me), user(other)]),
    Faults.none,
  );
  final r = Rig(journal: journal, seam: credential == null ? null : (_) => credential);
  final log = ListLogger();
  final marks = ReadMarks(transport: r.t, me: me, now: r.clock.now, timers: r.clock, logger: log);
  addTearDown(marks.dispose);
  r.t.start();
  final s = connect ? await r.connect() : FakeSocket(Uri(), const []);
  return (r, s, marks, log);
}

SyncResponse twoNew(SyncRequest req) => page(
      4,
      messages: [message(11), message(12)],
      conversations: [conversation(conv, headSeq: 12, firstUnreadSeq: 11)],
    );

void main() {
  group('the shared table', () {
    test('holds cases', () => expect(table.length, greaterThan(30)));

    for (final c in table) {
      test(c['name'], () => run(c));
    }
  });

  group('one completed catch-up sends a mark once', () {
    Map<String, Object?> advancedByAPage({required bool sessionLost}) => {
          'given': {
            'ready': true,
            'first_unread_seq': 8,
            'head_seq': 10,
            'messages': [
              {'seq': 8, 'by': 'ann'},
              {'seq': 10, 'by': 'ann'},
            ],
          },
          'steps': [
            {'at': 0, 'open': true},
            {'at': 100, 'caught_up': true},
            {'at': 100, 'visible': [10]},
            {
              'at': 1100,
              'expect': {
                'badge': 1,
                'rule': {'before': 8, 'count': 2},
                'sent': [8],
              },
            },
            {'at': 4000, 'catching_up': true},
            {
              'at': 4000,
              'page': {
                'first_unread_seq': 8,
                'head_seq': 10,
                'messages': [
                  {'seq': 9, 'by': 'ann'},
                ],
              },
            },
            if (sessionLost) {'at': 4100, 'ready': false},
            if (sessionLost) {'at': 4200, 'ready': true},
            {'at': 4300, 'caught_up': true},
            {
              'at': 10000,
              'expect': {
                'badge': 0,
                'rule': {'before': 8, 'count': sessionLost ? 3 : 2},
                'sent': [8, 10, if (sessionLost) 10],
              },
            },
          ],
        };

    test('one a page of it advanced, already sent, is not sent again', () => run(advancedByAPage(sessionLost: false)));
    test('unless the session it went on was lost', () => run(advancedByAPage(sessionLost: true)));
  });

  group('over the real transport', () {
    test('a message seen for its second is sent on the socket, with one info line', () async {
      final (r, s, marks, log) = await live();
      r.sync.answer = twoNew;
      marks.open(conv);
      await r.clock.advance(0);
      marks.setVisible([idOf(11), idOf(12)]);
      await r.clock.advance(readDwellMs - 1);
      expect(s.written_<ClientRead>(), isEmpty);
      expect(marks.badge(conv), 2);
      await r.clock.advance(1);
      final read = s.written_<ClientRead>().single;
      expect((read.conversationId, read.upToSeq), (conv, 12));
      expect(marks.badge(conv), 0);
      expect(marks.rule(conv), const NewRule(before: 11, count: 2));
      final line = log.lines.single;
      expect((line.level, line.msg), ('info', 'read sent'));
      expect(line.fields, {'conversation_id': conv, 'up_to_seq': 12});
    });

    test('a thread drawn from the stored journal waits for the page: the rule, and no read before it', () async {
      final (r, s, marks, _) = await live();
      final answer = Completer<Object>();
      r.sync.answer = (_) => answer.future;
      marks.open(conv);
      marks.setVisible([idOf(9), idOf(10)]);
      expect(marks.badge(conv), 0);
      expect(marks.rule(conv), isNull);
      await r.clock.advance(1500);
      s.frame(messageFrame(message(11)));
      await r.clock.advance(0);
      marks.setVisible([idOf(9), idOf(10), idOf(11)]);
      await r.clock.advance(readDwellMs);
      expect(marks.badge(conv), 0, reason: 'seen');
      expect(s.written_<ClientRead>(), isEmpty, reason: 'the visit is still settling');
      answer.complete(twoNew((after: 2, limit: null, authorization: null)));
      await r.clock.advance(0);
      expect(marks.rule(conv), const NewRule(before: 11, count: 2));
      expect([for (final f in s.written_<ClientRead>()) f.upToSeq], [11]);
    });

    test('a catch-up withheld for a refused token is asked for again when the refusal clears', () async {
      final credential = SwitchCredential();
      final (r, s, marks, _) = await live(credential: credential);
      r.sync.answer = (req) => page(req.after);
      marks.open(conv);
      await r.clock.advance(0);
      marks.setFront(false);
      credential.isRefused = true;
      s.frame(messageFrame(message(11)));
      await r.clock.advance(0);
      final before = r.sync.requests.length;
      expect(r.t.status().caughtUp, isTrue, reason: 'the stale report the rule has to see past');
      marks.setFront(true);
      marks.setVisible([idOf(10), idOf(11)]);
      await r.clock.advance(5000);
      expect(marks.badge(conv), 0);
      expect(s.written_<ClientRead>(), isEmpty);
      expect(r.sync.requests, hasLength(before));
      credential.isRefused = false;
      // Any status change carries it: here the heartbeat's next ping.
      await r.clock.advance(35000);
      expect(r.sync.requests.length, greaterThan(before));
      expect([for (final f in s.written_<ClientRead>()) f.upToSeq], [11]);
    });

    test('a mark made with no session goes after the next session has caught up', () async {
      final (r, s, marks, _) = await live();
      r.sync.answer = twoNew;
      marks.open(conv);
      await r.clock.advance(0);
      s.serverClose(1006);
      await r.clock.advance(0);
      marks.setVisible([idOf(11), idOf(12)]);
      await r.clock.advance(readDwellMs);
      expect(marks.badge(conv), 0);
      expect(s.written_<ClientRead>(), isEmpty);
      while (r.net.sockets.length < 2) {
        await r.clock.advance(100);
      }
      final next = await r.connect();
      expect([for (final f in next.written_<ClientRead>()) f.upToSeq], [12]);
    });
  });
}
