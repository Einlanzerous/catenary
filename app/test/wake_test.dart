// What a push wake does (lib/store/wake.dart), with no device: a temporary
// directory holding a real address, credential and journal, a fake `/sync`,
// and a recording notifier. No socket is ever opened, so every message here is
// one the client never received over one.

import 'dart:convert';
import 'dart:io';
import 'dart:isolate';

import 'package:catenary/store/address.dart';
import 'package:catenary/store/session.dart';
import 'package:catenary/store/wake.dart';
import 'package:catenary_client/catenary_client.dart';
import 'package:catenary_wire/catenary_wire.dart' as wire;
import 'package:flutter_test/flutter_test.dart';

const me = '11111111-1111-4111-8111-111111111111';
const them = '33333333-3333-4333-8333-333333333333';
const room = '44444444-4444-4444-8444-444444444444';
const direct = '55555555-5555-4555-8555-555555555555';

final class _Notifier implements Notifier {
  final shown = <Notice>[];
  final cancelled = <String>[];

  @override
  Future<void> show(Notice notice) async => shown.add(notice);

  @override
  Future<void> cancel(String conversationId) async => cancelled.add(conversationId);
}

wire.Message message(int logSeq, {String conversation = room, String author = them}) => wire.Message(
      id: '00000000-0000-4000-8000-${logSeq.toString().padLeft(12, '0')}',
      seq: logSeq,
      logSeq: logSeq,
      conversationId: conversation,
      authorId: author,
      at: '2026-12-13T12:00:00.000Z',
      text: 'words that must not reach a notification',
      state: wire.DeliveryState.sent,
    );

wire.Conversation conversation(String id, {bool muted = false, int? firstUnread = 1, bool isDirect = false}) => wire.Conversation(
      id: id,
      kind: isDirect ? wire.ConversationKind.direct : wire.ConversationKind.group,
      name: isDirect ? 'stored name' : 'Operations',
      otherMemberId: isDirect ? them : null,
      memberCount: 2,
      muted: muted,
      firstUnreadSeq: firstUnread,
      headSeq: 10,
    );

const theo = wire.User(id: them, name: 'Theo');

wire.SyncResponse page(List<wire.Message> messages, List<wire.Conversation> conversations, {required int logSeq, bool hasMore = false}) =>
    wire.SyncResponse(
      logSeq: logSeq,
      messages: messages,
      conversations: conversations,
      users: const [theo],
      hasMore: hasMore,
      serverTime: '2026-12-13T12:00:00.000Z',
    );

void main() {
  late Directory dir;
  late List<Uri> asked;
  late List<wire.SyncResponse> pages;
  late _Notifier notifier;

  Future<void> wake() => runWake(
        directory: dir.path,
        notifier: notifier,
        fetch: (req) async {
          asked.add(req.url);
          return HttpAnswer(200, jsonEncode(pages.removeAt(0).toJson()));
        },
      );

  Future<void> enroll() async {
    final store = openCredentialStore(dir.path);
    await enrollCredential(
      store,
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
    store.close();
    writeAddress(dir.path, 'https://chat.example.com');
  }

  setUp(() {
    dir = Directory.systemTemp.createTempSync('catenary-wake-');
    asked = [];
    pages = [];
    notifier = _Notifier();
  });
  tearDown(() => dir.deleteSync(recursive: true));

  test('a device that is not enrolled asks nothing and opens no file', () async {
    await wake();
    expect(asked, isEmpty);
    expect(notifier.shown, isEmpty);
    expect(dir.listSync(), isEmpty);
  });

  test('a wake pages /sync and notifies once per conversation, with no message content', () async {
    await enroll();
    pages = [
      page([message(1)], [conversation(room)], logSeq: 1, hasMore: true),
      page([message(2), message(3, conversation: direct)], [conversation(room), conversation(direct, isDirect: true)], logSeq: 3),
    ];
    await wake();
    expect(asked.map((u) => '${u.path}?${u.query}'), ['/sync?after=0', '/sync?after=1']);
    expect([for (final n in notifier.shown) (n.conversationId, n.title, n.body)], [
      (room, 'Operations', '2 new messages'),
      (direct, 'Theo', 'New message'),
    ]);
  });

  test('a second wake announces only a conversation with something newer, and counts what is still unseen', () async {
    await enroll();
    pages = [page([message(1), message(2, conversation: direct)], [conversation(room), conversation(direct, isDirect: true)], logSeq: 2)];
    await wake();
    notifier.shown.clear();
    pages = [page([message(3)], [conversation(room)], logSeq: 3)];
    await wake();
    expect(asked.last.query, 'after=2');
    expect([for (final n in notifier.shown) (n.conversationId, n.count)], [(room, 2)]);
  });

  test('muted, read elsewhere and your own are not announced', () async {
    await enroll();
    pages = [
      page(
        [message(1), message(2, conversation: direct), message(3, author: me)],
        [conversation(room, muted: true), conversation(direct, firstUnread: null, isDirect: true)],
        logSeq: 3,
      ),
    ];
    await wake();
    expect(notifier.shown, isEmpty);
    expect(notifier.cancelled, [direct], reason: 'a conversation read elsewhere has its notification taken down');
  });

  test('what the app had on screen when it was left is not announced by the next wake', () async {
    await enroll();
    markSeen(dir.path, me, [message(5)]);
    pages = [page([message(4), message(5), message(6)], [conversation(room)], logSeq: 6)];
    await wake();
    expect([for (final n in notifier.shown) n.count], [1]);
  });

  test("another account's marks are not this account's", () {
    markSeen(dir.path, them, [message(9)]);
    expect(readWakeMarks(dir.path, me), isNull);
  });

  test('with the app open a wake asks nothing and posts nothing; put away, it does both', () async {
    await enroll();
    final lifecycle = ManualLifecycle();
    final app = ForegroundHold(dir.path, lifecycle, onScreen: true);
    addTearDown(app.close);
    pages = [page([message(1)], [conversation(room)], logSeq: 1)];

    await wake();
    expect(asked, isEmpty);
    expect(notifier.shown, isEmpty);
    expect(notifier.cancelled, isEmpty);

    lifecycle.emit(LifecycleEvent.hidden);
    await wake();
    expect(asked, hasLength(1));
    expect([for (final n in notifier.shown) n.conversationId], [room]);

    lifecycle.emit(LifecycleEvent.visible);
    notifier.shown.clear();
    await wake();
    expect(asked, hasLength(1));
    expect(notifier.shown, isEmpty);
  });

  test("the app's lock is seen from another isolate, which is where a wake runs", () async {
    final app = ForegroundHold(dir.path, ManualLifecycle(), onScreen: true);
    final path = dir.path;
    expect(await Isolate.run(() => appIsOpen(path)), isTrue);
    app.close();
    expect(await Isolate.run(() => appIsOpen(path)), isFalse);
  });

  test('an app that is gone leaves nothing behind, and one started off screen holds nothing', () async {
    await enroll();
    ForegroundHold(dir.path, ManualLifecycle(), onScreen: true).close();
    final hidden = ForegroundHold(dir.path, ManualLifecycle(), onScreen: false);
    addTearDown(hidden.close);
    expect(appIsOpen(dir.path), isFalse);
    pages = [page([message(1)], [conversation(room)], logSeq: 1)];
    await wake();
    expect(notifier.shown, hasLength(1));
  });

  test('an app opened while the wake was syncing is not notified over', () async {
    await enroll();
    ForegroundHold? app;
    addTearDown(() => app?.close());
    await runWake(
      directory: dir.path,
      notifier: notifier,
      fetch: (req) async {
        app = ForegroundHold(dir.path, ManualLifecycle(), onScreen: true);
        return HttpAnswer(200, jsonEncode(page([message(1)], [conversation(room)], logSeq: 1).toJson()));
      },
    );
    expect(notifier.shown, isEmpty);
    expect(readWakeMarks(dir.path, me), isNull);
  });

  test('a registration is PUT with the generated body, and a server without push answers off', () async {
    final sent = <HttpExchange>[];
    var status = 204;
    final api = PushApi(
      baseUrl: 'https://chat.example.com/',
      credential: HeldCredential(const Credential(userId: me, deviceId: me, accessToken: 'access')),
      fetch: (req) async {
        sent.add(req);
        return HttpAnswer(status, '');
      },
    );
    expect(await api.register('token-1'), PushRegistered.done);
    expect((sent.single.method, sent.single.url.path, sent.single.body), ('PUT', '/push-token', '{"token":"token-1"}'));
    status = 404;
    expect(await api.register('token-1'), PushRegistered.off);
    status = 503;
    expect(await api.register('token-1'), PushRegistered.failed);
  });
}
