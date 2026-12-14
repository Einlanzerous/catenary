// A wake sends what is queued (lib/store/wake.dart, CANT-411), with no device:
// real credential, journal and outbox files, and a fake server that answers
// `hello`, `send` and `/sync` and records every frame a client sent. "The app"
// is a real AppStore over the same directory.

import 'dart:async';
import 'dart:convert';
import 'dart:io';

import 'package:catenary/store/address.dart';
import 'package:catenary/store/app_store.dart';
import 'package:catenary/store/session.dart';
import 'package:catenary/store/wake.dart';
import 'package:catenary_client/catenary_client.dart';
import 'package:catenary_wire/catenary_wire.dart' as wire;
import 'package:flutter_test/flutter_test.dart';

const me = '11111111-1111-4111-8111-111111111111';
const room = '44444444-4444-4444-8444-444444444444';
const at = '2026-12-13T12:00:00.000Z';

/// One server for every socket a test opens. [sent] is every `send` frame,
/// from any of them; each is acked and echoed to its author.
final class _Server {
  final sent = <wire.ClientSend>[];
  var dials = 0;

  /// While true, a `send` is recorded and never answered.
  var silent = false;

  /// While set, a `send` is recorded and answered once this completes.
  Completer<void>? held;

  WebSocketLike connect(Uri url, List<String> protocols) {
    dials++;
    final socket = _Socket(this);
    scheduleMicrotask(() => socket.onOpen?.call());
    return socket;
  }

  /// What the server stored. Served by `/sync` too: a live frame for a
  /// conversation the client does not hold yet is discarded and asked for.
  final stored = <wire.Message>[];

  Future<HttpAnswer> fetch(HttpExchange req) async {
    final after = int.parse(req.url.queryParameters['after'] ?? '0');
    return HttpAnswer(
        200,
        jsonEncode(wire.SyncResponse(
          logSeq: stored.length,
          messages: [
            for (final m in stored)
              if (m.logSeq > after) m,
          ],
          conversations: const [wire.Conversation(id: room, kind: wire.ConversationKind.group, name: 'Operations', memberCount: 2, headSeq: 0)],
          users: const [],
          hasMore: false,
          serverTime: at,
        ).toJson()));
  }
}

final class _Socket implements WebSocketLike {
  _Socket(this.server);

  final _Server server;
  var closed = false;

  @override
  void Function()? onOpen;
  @override
  void Function(Object? data)? onMessage;
  @override
  void Function(int? code)? onClose;

  void _answer(wire.ServerFrame frame) => scheduleMicrotask(() => onMessage?.call(jsonEncode(frame.toJson())));

  @override
  void send(String data) {
    if (closed) throw StateError('closed');
    final frame = wire.ClientFrame.fromJson(jsonDecode(data));
    switch (frame) {
      case wire.ClientHello():
        _answer(const wire.ServerReady(
            sessionId: '66666666-6666-4666-8666-666666666666', serverTime: at, heartbeatIntervalSec: 30, missedPongLimit: 2, logSeq: 0, resumed: false));
      case wire.ClientSend():
        server.sent.add(frame);
        if (server.silent) return;
        unawaited((server.held?.future ?? Future<void>.value()).then((_) => _store(frame)));
      default:
    }
  }

  void _store(wire.ClientSend frame) {
    // Deduplicated on client_id, as the server does.
    var held = server.stored.where((m) => m.clientId == frame.clientId).firstOrNull;
    if (held == null) {
      final n = server.stored.length + 1;
      held = wire.Message(
          id: '00000000-0000-4000-8000-${n.toString().padLeft(12, '0')}',
          seq: n,
          logSeq: n,
          conversationId: frame.conversationId,
          authorId: me,
          at: at,
          text: frame.text,
          clientId: frame.clientId,
          state: wire.DeliveryState.sent);
      server.stored.add(held);
    }
    _answer(wire.ServerAck(clientId: frame.clientId, messageId: held.id, conversationId: held.conversationId, seq: held.seq, logSeq: held.logSeq, at: at));
    _answer(wire.ServerMessageFrame(message: held));
  }

  @override
  void close([int? code, String? reason]) => closed = true;
}

final class _Notifier implements Notifier {
  @override
  Future<void> show(Notice notice) async {}

  @override
  Future<void> cancel(String conversationId) async {}
}

void main() {
  late Directory dir;
  late _Server server;

  Future<void> wake({Duration deadline = const Duration(seconds: 10)}) async {
    await runWake(directory: dir.path, notifier: _Notifier(), fetch: server.fetch);
    await drainOutbox(directory: dir.path, fetch: server.fetch, connect: server.connect, deadline: deadline, poll: const Duration(milliseconds: 20));
  }

  /// The app over the same files: on screen, or a process still alive behind
  /// another one.
  AppStore app({bool onScreen = true, Lifecycle? lifecycle}) => AppStore(SessionSeams(
      directory: dir.path, lifecycle: lifecycle ?? ManualLifecycle(), fetch: server.fetch, connect: server.connect, onScreen: () => onScreen));

  /// Stores entries as an app with no connection would, and closes the file.
  Future<List<String>> queue(List<String> texts) async {
    final outbox = await Outbox.open(store: SqliteOutboxStore.open('${dir.path}/$outboxFileName'), transport: const NullTransport(), accountId: me);
    final ids = [for (final t in texts) (await outbox.compose(OutboxDraft(conversationId: room, text: t))).clientId];
    outbox.close();
    return ids;
  }

  Future<List<OutboxEntry>> queued() async {
    final store = SqliteOutboxStore.open('${dir.path}/$outboxFileName');
    try {
      return await store.list();
    } finally {
      store.close();
    }
  }

  setUp(() async {
    dir = Directory.systemTemp.createTempSync('catenary-wake-send-');
    server = _Server();
    final credentials = openCredentialStore(dir.path);
    await enrollCredential(
      credentials,
      inProcessLock(),
      const StoredCredential(
        userId: me,
        deviceId: '22222222-2222-4222-8222-222222222222',
        accessToken: 'access',
        accessExpiresAt: 4102444800000,
        refreshToken: 'refresh',
        refreshExpiresAt: 4102444800000,
      ),
    );
    credentials.close();
    writeAddress(dir.path, 'https://chat.example.com');
  });
  tearDown(() => dir.deleteSync(recursive: true));

  test('a wake with nothing queued opens no socket', () async {
    await queue([]);
    await wake();
    expect(server.dials, 0);
  });

  test('a message queued with the app closed is sent by a wake, under its own client_id', () async {
    final ids = await queue(['one', 'two']);
    await wake();
    expect([for (final s in server.sent) (s.clientId, s.text)], [(ids[0], 'one'), (ids[1], 'two')]);
    expect(await queued(), isEmpty);
  });

  /// Waits for [done], or fails.
  Future<void> until(bool Function() done) async {
    for (var i = 0; !done(); i++) {
      if (i > 500) fail('timed out');
      await Future<void>.delayed(const Duration(milliseconds: 10));
    }
  }

  // The app is off screen, so the wake does not stand aside. The answer is
  // held back until both are connected and have had time to send, so the
  // entry is pending and unacked for both at once.
  for (final appFirst in [true, false]) {
    test('the app and a wake running together send it once (${appFirst ? 'app' : 'wake'} first)', () async {
      final ids = await queue(['once']);
      server.held = Completer();
      final store = app(onScreen: false);
      addTearDown(store.dispose);
      final Future<void> woke;
      if (appFirst) {
        await store.start();
        await until(() => server.sent.isNotEmpty);
        woke = wake();
      } else {
        woke = wake();
        await until(() => server.sent.isNotEmpty);
        await store.start();
      }
      await until(() => server.dials == 2);
      // Several drain-lock retries and re-reads.
      await Future<void>.delayed(const Duration(milliseconds: 1500));
      expect([for (final s in server.sent) s.clientId], ids);
      server.held!.complete();
      await woke;
      await until(() => store.conversations.isNotEmpty);
      expect([for (final s in server.sent) s.clientId], ids);
      expect(await queued(), isEmpty);
    });
  }

  test('with the app open a wake neither syncs nor opens a socket, and the app sends', () async {
    final ids = await queue(['mine']);
    server.held = Completer();
    final store = app();
    addTearDown(store.dispose);
    await store.start();
    await until(() => server.sent.isNotEmpty);
    var asked = 0;
    Future<HttpAnswer> counted(HttpExchange req) {
      asked++;
      return server.fetch(req);
    }

    await runWake(directory: dir.path, notifier: _Notifier(), fetch: counted);
    await drainOutbox(directory: dir.path, fetch: counted, connect: server.connect);
    expect(asked, 0);
    expect(server.dials, 1, reason: "the app's own");
    server.held!.complete();
    await until(() => store.conversations.isNotEmpty);
    await pumpEventQueue();
    expect([for (final s in server.sent) s.clientId], ids);
  });

  test('an app opened while a wake is sending is left the rest, under the same client_id', () async {
    final ids = await queue(['handover']);
    server.held = Completer();
    final woke = wake();
    await until(() => server.sent.isNotEmpty);
    final lifecycle = ManualLifecycle();
    final store = app(lifecycle: lifecycle);
    addTearDown(store.dispose);
    await store.start();
    // The wake lets go well inside its deadline, with the answer still out.
    await woke.timeout(const Duration(seconds: 3));
    await until(() => server.sent.length == 2);
    expect([for (final s in server.sent) s.clientId], [ids.single, ids.single]);
    server.held!.complete();
    await until(() => store.conversations.isNotEmpty && store.conversations.single.messages.length == 1);
    await pumpEventQueue();
    expect(server.stored, hasLength(1));
  });

  test('a send the wake did not finish stays queued, and goes again under the same client_id', () async {
    final ids = await queue(['slow']);
    server.silent = true;
    await wake(deadline: const Duration(milliseconds: 500));
    expect([for (final e in await queued()) (e.clientId, e.status)], [(ids.single, OutboxStatus.pending)]);
    server.silent = false;
    await wake();
    expect([for (final s in server.sent) s.clientId], [ids.single, ids.single]);
    expect(await queued(), isEmpty);
  });
}
