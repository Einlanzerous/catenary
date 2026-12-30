// CANT-456: what the app reports to the read marks, and what it draws from
// them — over the real app, store and `ReadMarks`, with a hand-driven
// transport in the place of the socket. The rule itself is
// schema/vectors/read-mark.json's, which dart-client's own test runs.

import 'dart:async';
import 'dart:io';

import 'package:catenary/main.dart';
import 'package:catenary/rail.dart';
import 'package:catenary/tokens.dart';
import 'package:catenary/store/address.dart';
import 'package:catenary/store/app_store.dart';
import 'package:catenary/store/connection.dart';
import 'package:catenary/store/conversation.dart';
import 'package:catenary/store/session.dart';
import 'package:catenary/store/status.dart';
import 'package:catenary/theme.dart';
import 'package:catenary/thread.dart';
import 'package:catenary/widgets/link_card.dart';
import 'package:catenary/widgets/photo.dart';
import 'package:catenary_client/catenary_client.dart';
import 'package:catenary_wire/catenary_wire.dart' as wire;
import 'package:flutter/material.dart';
import 'package:flutter/services.dart';
import 'package:flutter_test/flutter_test.dart';

import 'app_store_test.dart' show credential, status;
import 'picture_source_fake.dart' show decoded, png;

const me = '11111111-1111-4111-8111-111111111111';
const them = '33333333-3333-4333-8333-333333333333';
const other = '44444444-4444-4444-8444-444444444444';
const room = 'aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa';

String idOf(int seq) => '${seq.toString().padLeft(8, '0')}-0000-4000-8000-000000000000';

wire.Message message(int seq, {String author = them, String? text, String? clientId, DateTime? at, List<wire.Attachment> attachments = const []}) => wire.Message(
      attachments: attachments,
      clientId: clientId,
      id: idOf(seq),
      seq: seq,
      logSeq: seq,
      conversationId: room,
      authorId: author,
      at: (at ?? DateTime.utc(2026, 10, 4, 12).add(Duration(seconds: seq))).toIso8601String(),
      text: text ?? 'message number $seq',
      state: wire.DeliveryState.sent,
    );

wire.Conversation record({required int head, int? firstUnread}) => wire.Conversation(
      id: room,
      kind: wire.ConversationKind.group,
      name: 'Kitchen Table',
      memberCount: 3,
      headSeq: head,
      firstUnreadSeq: firstUnread,
    );

TransportStatus _ready(bool caughtUp) => status(ready: true, caughtUp: caughtUp);

/// A session that is ready. A catch-up completes on the next microtask.
final class _Transport implements Transport {
  _Transport(this.records, this.messages);

  List<wire.Conversation> records;
  final List<wire.Message> messages;
  final reads = <wire.ClientRead>[];
  final _status = <void Function(TransportStatus)>[];
  final _apply = <void Function(Applied)>[];
  final _typing = <void Function(wire.ServerTyping)>[];

  void typingBy(List<String> userIds) {
    for (final l in List.of(_typing)) {
      l(wire.ServerTyping(conversationId: room, userIds: userIds));
    }
  }
  var _caughtUp = true;

  @override
  TransportStatus status() => _ready(_caughtUp);

  void _emit() {
    for (final l in List.of(_status)) {
      l(status());
    }
  }

  /// What the journal would announce after a write.
  void arrive(List<wire.Message> more, {AppliedSource source = AppliedSource.live, List<wire.Conversation> conversations = const []}) {
    messages.addAll(more);
    for (final l in List.of(_apply)) {
      l(Applied(source: source, cursor: 1, messages: more, conversations: conversations));
    }
  }

  @override
  void catchUp() {
    _caughtUp = false;
    _emit();
    scheduleMicrotask(() {
      _caughtUp = true;
      _emit();
    });
  }

  @override
  void read(wire.ClientRead f) => reads.add(f);
  @override
  void Function() subscribe(void Function(TransportStatus s) fn) {
    _status.add(fn);
    return () => _status.remove(fn);
  }

  @override
  void Function() onApply(void Function(Applied e) fn) {
    _apply.add(fn);
    return () => _apply.remove(fn);
  }

  @override
  JournalSnapshot snapshot() => JournalSnapshot(
        cursor: 1,
        messages: List.of(messages),
        conversations: records,
        users: const [wire.User(id: them, name: 'Theo'), wire.User(id: other, name: 'Nadia'), wire.User(id: me, name: 'Ash')],
      );

  @override
  void start() {}
  @override
  void stop() {}
  @override
  void retryNow() {}
  @override
  Future<void> refreshIfDue() async {}
  @override
  Future<wire.ServerAck> send(wire.ClientSend f) => Completer<wire.ServerAck>().future;
  @override
  void typing(wire.ClientTyping f) {}
  @override
  void Function() onSessionEnd(void Function(SessionEnd e) fn) => () {};
  @override
  void Function() onTyping(void Function(wire.ServerTyping f) fn) {
    _typing.add(fn);
    return () => _typing.remove(fn);
  }
}

void main() {
  late Directory dir;
  late _Transport transport;
  late AppStore store;

  setUp(() => dir = Directory.systemTemp.createTempSync('catenary-read-'));
  tearDown(() => dir.deleteSync(recursive: true));

  void phone(WidgetTester tester) {
    tester.view
      ..physicalSize = const Size(390, 844)
      ..devicePixelRatio = 1;
    addTearDown(tester.view.reset);
  }

  void lifecycle(WidgetTester tester, List<AppLifecycleState> states) {
    for (final s in states) {
      tester.binding.handleAppLifecycleStateChanged(s);
    }
  }

  // The binding's fake clock, which its timers run on. Kept when the test has
  // ended, where the binding no longer says.
  var last = 0;
  int now(WidgetTester tester) => tester.binding.inTest ? last = tester.binding.clock.now().millisecondsSinceEpoch : last;

  /// The app on the rail, over one room holding [count] messages of another's.
  /// [run] is how many messages in a row each author writes before the other
  /// takes over; 0 is one author throughout, so the whole log is one row.
  Future<void> boot(WidgetTester tester, {int count = 3, int? firstUnread = 1, int run = 0, MediaFetch? media, Map<int, List<wire.Attachment>> attached = const {}}) async {
    phone(tester);
    // The pulses hold still, so that a frame settles; routes still move.
    tester.platformDispatcher.accessibilityFeaturesTestValue = const FakeAccessibilityFeatures(disableAnimations: true);
    addTearDown(tester.platformDispatcher.clearAccessibilityFeaturesTestValue);
    lifecycle(tester, [AppLifecycleState.resumed]);
    transport = _Transport([record(head: count, firstUnread: firstUnread)], [
      for (var i = 1; i <= count; i++) message(i, author: run > 0 && (i - 1) ~/ run % 2 == 1 ? other : them, attachments: attached[i] ?? const []),
    ]);
    await tester.runAsync(() async {
      final credentials = openCredentialStore(dir.path);
      // A second boot over the same directory is the next launch.
      if (await credentials.read() == null) await enrollCredential(credentials, inProcessLock(), credential());
      credentials.close();
      writeAddress(dir.path, 'http://192.168.1.20:4012');
      store = AppStore(
        SessionSeams(
          directory: dir.path,
          lifecycle: ManualLifecycle(),
          fetch: (_) async => const HttpAnswer(503, ''),
          transportFactory: (_) => transport,
          mediaFetch: media,
        ),
        () => now(tester),
      );
      expect(await store.start(), isTrue);
    });
    await tester.pumpWidget(CatenaryApp(store: store));
    await tester.pump();
  }

  Future<void> end(WidgetTester tester) async {
    await tester.pumpWidget(const SizedBox());
    await tester.runAsync(() async => store.dispose());
  }

  Future<void> openRoom(WidgetTester tester) async {
    await tester.tap(find.byKey(const ValueKey('rail-$room')));
    await tester.pumpAndSettle();
  }

  Future<void> back(WidgetTester tester) async {
    await tester.tap(find.byKey(const ValueKey('thread-back')));
    await tester.pumpAndSettle();
  }

  /// Longer than the second a message must be on screen, and than the gap
  /// between two sends.
  Future<void> dwell(WidgetTester tester) async {
    for (var i = 0; i < 6; i++) {
      await tester.pump(const Duration(milliseconds: 500));
    }
  }

  List<int> sent() => [for (final r in transport.reads) r.upToSeq];

  Finder badge(String count) => find.descendant(of: find.byKey(const ValueKey('rail-unread')), matching: find.text(count));

  ScrollPosition scroll(WidgetTester tester) =>
      tester.state<ScrollableState>(find.descendant(of: find.byType(ThreadScreen), matching: find.byType(Scrollable)).first).position;

  double top(WidgetTester tester, String text) => tester.getTopLeft(find.text(text)).dy;

  testWidgets('a read is sent only from the current route of a resumed app', (tester) async {
    await boot(tester);
    lifecycle(tester, [AppLifecycleState.inactive]);
    await openRoom(tester);
    await dwell(tester);
    expect(sent(), isEmpty, reason: 'inactive: the shade, or the app switcher');

    lifecycle(tester, [AppLifecycleState.hidden, AppLifecycleState.paused]);
    await dwell(tester);
    expect(sent(), isEmpty, reason: 'paused');

    final nav = tester.state<NavigatorState>(find.byType(Navigator));
    unawaited(nav.push(MaterialPageRoute<void>(builder: (_) => const Scaffold(body: Text('over the thread')))));
    lifecycle(tester, [AppLifecycleState.hidden, AppLifecycleState.inactive, AppLifecycleState.resumed]);
    await tester.pumpAndSettle();
    await dwell(tester);
    expect(sent(), isEmpty, reason: 'under another route');

    nav.pop();
    await tester.pumpAndSettle();
    await dwell(tester);
    expect(sent(), [3]);
    await end(tester);
  });

  testWidgets('the rule is held for the visit while the badge clears, and no read goes for a message below', (tester) async {
    await boot(tester);
    expect(badge('3'), findsOneWidget);
    await openRoom(tester);
    await dwell(tester);
    expect(sent(), [3]);
    expect(find.text('3 NEW'), findsOneWidget);
    await back(tester);
    expect(find.byKey(const ValueKey('rail-unread')), findsNothing);
    await end(tester);
  });

  /// The accent bar: the 3px strip at the row's leading edge.
  Finder bar(WidgetTester tester) {
    final accent = CatenaryTokens.of(tester.element(find.byType(RailScreen))).accentWire;
    return find.descendant(
      of: find.byKey(const ValueKey('rail-$room')),
      matching: find.byWidgetPredicate((w) => w is Container && w.color == accent && w.constraints?.maxWidth == 3),
    );
  }

  testWidgets('after Back, the row just left keeps the bar, badges what arrives and reads nothing', (tester) async {
    await boot(tester);
    await openRoom(tester);
    await dwell(tester);
    await back(tester);
    expect(bar(tester), findsOneWidget);
    expect(find.byKey(const ValueKey('rail-unread')), findsNothing);
    expect(store.conversation(room)!.rule, isNull, reason: 'Back ended the visit');
    transport.arrive([message(4)]);
    await tester.pump();
    expect(badge('1'), findsOneWidget);
    expect(bar(tester), findsOneWidget);
    await dwell(tester);
    expect(sent(), [3], reason: 'nothing is read from the list');
    await end(tester);
  });

  // 60: the reader a little up, within what the list keeps laid out below the
  // screen. 900: well past it.
  for (final (up, run) in const [(60.0, 0), (900.0, 0), (60.0, 3), (900.0, 3), (3000.0, 3), (900.0, 1)]) {
    testWidgets('scrolled up $up px over runs of $run, the thread holds its place on an arrival', (tester) async {
      await boot(tester, count: 200, firstUnread: null, run: run);
      await openRoom(tester);
      scroll(tester).jumpTo(up);
      await tester.pumpAndSettle();
      // Some message in the middle of the screen.
      final watched = [for (var i = 200; i > 0; i--) 'message number $i'].firstWhere((text) {
        final found = find.text(text).evaluate();
        return found.isNotEmpty && top(tester, text) > 200 && top(tester, text) < 500;
      });
      final was = top(tester, watched);

      // Into the newest run; then a new author, so a new run; then a tall one.
      for (final m in [message(201), message(202, author: other), message(203, author: other, text: 'tall\n' * 30), message(204)]) {
        transport.arrive([m]);
        await tester.pump();
        expect(top(tester, watched), was, reason: 'after seq ${m.seq}, in its first frame');
        await tester.pumpAndSettle();
        expect(top(tester, watched), was, reason: 'after seq ${m.seq}');
      }
      for (final typing in [[other], <String>[]]) {
        transport.typingBy(typing);
        await tester.pumpAndSettle();
        expect(top(tester, watched), was, reason: 'typing: ${typing.length}');
      }
      await dwell(tester);
      expect(sent().where((s) => s > 200), isEmpty, reason: 'what is below the screen is not read');

      // And all of it is there, at the bottom.
      // Down by hand: the list learns the height of what arrived below as it
      // gets there.
      for (var i = 0; i < 40 && find.text('message number 204').evaluate().isEmpty; i++) {
        await tester.drag(find.descendant(of: find.byType(ThreadScreen), matching: find.byType(Scrollable)).first, const Offset(0, -300));
        await tester.pumpAndSettle();
      }
      expect(find.text('message number 204'), findsOneWidget);
      await end(tester);
    });
  }

  testWidgets('at the bottom the thread follows an arrival, and then reads it', (tester) async {
    await boot(tester, count: 80, firstUnread: null);
    await openRoom(tester);
    transport.arrive([message(81, author: other, text: 'tall\n' * 10)]);
    await tester.pumpAndSettle();
    transport.arrive([message(82)]);
    await tester.pumpAndSettle();
    expect(scroll(tester).pixels, 0);
    expect(find.text('message number 82'), findsOneWidget);
    await dwell(tester);
    expect(sent().last, 82);
    await end(tester);
  });

  for (final (up, run) in const [(900.0, 0), (60.0, 3), (3000.0, 3)]) {
    testWidgets('your own send takes a thread scrolled up $up px over runs of $run to the bottom', (tester) async {
    await boot(tester, count: 200, firstUnread: null, run: run);
    await openRoom(tester);
    scroll(tester).jumpTo(up);
    await tester.pumpAndSettle();
    await tester.runAsync(() => store.send(room, 'mine, just now'));
    await tester.pumpAndSettle();
    expect(scroll(tester).pixels, 0);
    expect(find.text('mine, just now'), findsOneWidget);
    await end(tester);
    });
  }

  testWidgets('the ack of your own send does not move a reader who has scrolled up since', (tester) async {
    await boot(tester, count: 80, firstUnread: null, run: 3);
    await openRoom(tester);
    await tester.runAsync(() => store.send(room, 'mine, just now'));
    await tester.pumpAndSettle();
    final clientId = store.conversation(room)!.messages.last.clientId;
    expect(clientId, isNotNull);
    scroll(tester).jumpTo(900);
    await tester.pumpAndSettle();
    final watched = [for (var i = 80; i > 0; i--) 'message number $i'].firstWhere((text) {
      return find.text(text).evaluate().isNotEmpty && top(tester, text) > 200 && top(tester, text) < 500;
    });
    final was = top(tester, watched);
    transport.arrive([message(81, author: me, text: 'mine, just now', clientId: clientId, at: DateTime.now().toUtc())]);
    await tester.pumpAndSettle();
    expect(top(tester, watched), was);
    expect(find.byKey(const ValueKey('thread-new-pill')), findsNothing, reason: 'your own is not counted');
    await end(tester);
  });

  // More at once than the list keeps laid out, as a catch-up delivers.
  for (final up in const [60.0, 900.0, 3000.0]) {
    testWidgets('scrolled up $up px, the thread holds its place when 150 arrive at once', (tester) async {
      await boot(tester, count: 200, firstUnread: null, run: 3);
      await openRoom(tester);
      scroll(tester).jumpTo(up);
      await tester.pumpAndSettle();
      final watched = [for (var i = 200; i > 0; i--) 'message number $i'].firstWhere((text) {
        return find.text(text).evaluate().isNotEmpty && top(tester, text) > 200 && top(tester, text) < 500;
      });
      final was = top(tester, watched);
      transport.arrive([for (var i = 201; i <= 350; i++) message(i, author: (i - 1) ~/ 3 % 2 == 1 ? other : them)]);
      await tester.pump();
      await tester.pump();
      expect(top(tester, watched), was);
      await tester.pumpAndSettle();
      expect(top(tester, watched), was);
      await end(tester);
    });
  }

  testWidgets('a reader who leaps a long way is left where they land', (tester) async {
    await boot(tester, count: 200, firstUnread: null, run: 3);
    await openRoom(tester);
    for (final to in [900.0, 3000.0, 200.0, 4000.0]) {
      scroll(tester).jumpTo(to);
      await tester.pumpAndSettle();
      expect(scroll(tester).pixels, to);
    }
    await end(tester);
  });

  testWidgets('the rule moving on return to front does not move a scrolled-up reader', (tester) async {
    await boot(tester, count: 200, firstUnread: 190, run: 3);
    await openRoom(tester);
    await dwell(tester);
    scroll(tester).jumpTo(900);
    await tester.pumpAndSettle();
    final watched = [for (var i = 200; i > 0; i--) 'message number $i'].firstWhere((text) {
      return find.text(text).evaluate().isNotEmpty && top(tester, text) > 200 && top(tester, text) < 500;
    });
    final was = top(tester, watched);
    // The server's record, served again after the read.
    transport.arrive(const [], source: AppliedSource.page, conversations: [record(head: 200)]);
    lifecycle(tester, [AppLifecycleState.inactive]);
    transport.arrive([message(201), message(202, author: other)]);
    await tester.pumpAndSettle();
    lifecycle(tester, [AppLifecycleState.resumed]);
    await tester.pumpAndSettle();
    expect(top(tester, watched), was);
    expect(store.conversation(room)!.rule!.before, 201);
    await end(tester);
  });

  testWidgets('a tapped notification for the open conversation leaves it reading', (tester) async {
    await boot(tester);
    await openRoom(tester);
    await dwell(tester);
    store.requestOpen(room);
    await tester.pumpAndSettle();
    transport.arrive([message(4)]);
    await tester.pumpAndSettle();
    await dwell(tester);
    expect(find.byType(ThreadScreen), findsOneWidget);
    expect(sent().last, 4);
    await end(tester);
  });

  testWidgets('a cold start reopens the thread and it reads what it shows', (tester) async {
    await boot(tester);
    await openRoom(tester);
    await end(tester);
    await boot(tester, count: 3);
    await dwell(tester);
    expect(find.byType(ThreadScreen), findsOneWidget);
    expect(sent(), [3]);
    await end(tester);
  });

  testWidgets('a page showing a conversation read is what takes its notification down', (tester) async {
    await boot(tester);
    final cancelled = <String>[];
    store.onRead = cancelled.add;
    transport.arrive(const [], source: AppliedSource.page, conversations: [record(head: 3, firstUnread: 2)]);
    transport.arrive(const [], conversations: [record(head: 3)]);
    expect(cancelled, isEmpty, reason: 'unread, and then not a page');
    transport.arrive(const [], source: AppliedSource.page, conversations: [record(head: 3)]);
    expect(cancelled, [room]);
    await tester.pump();
    await end(tester);
  });

  // CANT-475: the "↓ N NEW" pill, M-NEW-01.

  final pill = find.byKey(const ValueKey('thread-new-pill'));
  Finder pillSays(int n) => find.descendant(of: pill, matching: find.text('↓ $n NEW'));

  Finder log(WidgetTester tester) => find.descendant(of: find.byType(ThreadScreen), matching: find.byType(Scrollable)).first;

  /// The room open over [count] messages, the reader [up] px from the bottom.
  Future<void> scrolledUp(WidgetTester tester, {double up = 900, int count = 200, int run = 3}) async {
    await boot(tester, count: count, firstUnread: null, run: run);
    await openRoom(tester);
    scroll(tester).jumpTo(up);
    await tester.pumpAndSettle();
  }

  testWidgets('the pill counts what others sent below the screen, moving nothing and reading nothing', (tester) async {
    await scrolledUp(tester);
    expect(pill, findsNothing, reason: 'scrolled up with nothing new');
    final watched = [for (var i = 200; i > 0; i--) 'message number $i'].firstWhere((text) {
      return find.text(text).evaluate().isNotEmpty && top(tester, text) > 200 && top(tester, text) < 500;
    });
    final was = top(tester, watched);
    await dwell(tester);
    final reads = sent();

    transport.arrive([message(201), message(202, author: other)]);
    await tester.pumpAndSettle();
    expect(pillSays(2), findsOneWidget);
    expect(top(tester, watched), was);
    final box = tester.getRect(pill);
    expect(box.height, 44);
    expect(box.bottom, tester.getRect(log(tester)).bottom - 12, reason: '12 above the composer');
    await tester.pump(const Duration(seconds: 1));
    expect(tester.getRect(pill), box, reason: 'it arrives in place');
    await dwell(tester);
    expect(sent(), reads);

    scroll(tester).jumpTo(0);
    await tester.pumpAndSettle();
    for (var i = 0; i < 10 && scroll(tester).pixels > 0; i++) {
      scroll(tester).jumpTo(0);
      await tester.pumpAndSettle();
    }
    expect(pill, findsNothing, reason: 'all reached');
    scroll(tester).jumpTo(900);
    await tester.pumpAndSettle();
    expect(pill, findsNothing, reason: 'reached once is reached');
    await end(tester);
  });

  testWidgets('a photo or card that loads while the reader is scrolled up moves nothing and changes no count', (tester) async {
    wire.ImageAttachment photo(int n) => wire.ImageAttachment(url: '/media/p$n?kid=1&sig=s', filename: 'IMG_$n.JPG', width: 120, height: 80, bytes: 5000);
    wire.LinkAttachment card(int n) => wire.LinkAttachment(
          url: 'https://a.example/$n',
          title: 'Page $n',
          imageUrl: '/media/c$n?kid=1&sig=s',
          imageWidth: 120,
          imageHeight: 80,
          imagePlaceholder: 'LEHV6nWB2yk8pyo0adR*.7kCMdnj',
        );
    final bytes = await png(tester, 120, 80);
    final gate = Completer<void>();
    final asked = <String>[];
    await boot(
      tester,
      count: 200,
      firstUnread: null,
      run: 3,
      attached: {
        196: [photo(196)],
        197: [card(197)],
      },
      media: (x) async {
        asked.add(x.url.path);
        await gate.future;
        return MediaAnswer(200, bytes, const {'content-type': 'image/png'});
      },
    );
    await openRoom(tester);
    scroll(tester).jumpTo(300);
    await tester.pumpAndSettle();
    transport.arrive([
      message(201, attachments: [photo(201), card(202)]),
      message(202, author: other),
    ]);
    await tester.pumpAndSettle();
    expect(pillSays(2), findsOneWidget);
    // One of each held, and one of each arrived below it.
    expect(asked, containsAll([for (final n in ['p196', 'c197', 'p201', 'c202']) '/device-media/$n']));
    final view = tester.getRect(log(tester));
    final shown = [
      for (var i = 200; i > 0; i--)
        if (find.text('message number $i').evaluate().isNotEmpty && view.contains(tester.getCenter(find.text('message number $i')))) 'message number $i',
    ];
    expect(shown, isNotEmpty);
    Map<String, double> tops() => {for (final text in shown) text: top(tester, text)};
    final was = tops();
    final pixels = scroll(tester).pixels;
    final box = tester.getRect(pill);
    final drawn = find.byType(Image, skipOffstage: false);
    expect(drawn, findsNothing, reason: 'nothing has loaded yet');

    gate.complete();
    for (var i = 0; i < 4; i++) {
      await tester.runAsync(() => Future<void>.delayed(const Duration(milliseconds: 20)));
      await tester.pump();
      expect(tops(), was, reason: 'no frame moves the thread');
      expect(pillSays(2), findsOneWidget);
    }
    await decoded(tester);
    for (final kind in [ImageBlock, LinkCard]) {
      final all = find.byType(kind, skipOffstage: false);
      final rects = [for (var i = 0; i < all.evaluate().length; i++) tester.getRect(all.at(i))];
      expect(find.descendant(of: all, matching: drawn), findsNWidgets(rects.length), reason: 'every $kind laid out has its picture');
      expect(rects.where(view.overlaps), isNotEmpty, reason: 'one $kind loaded on screen');
      expect(rects.where((r) => r.top >= view.bottom), isNotEmpty, reason: 'and one below it');
    }
    expect(tops(), was);
    expect(scroll(tester).pixels, pixels);
    expect(pillSays(2), findsOneWidget);
    expect(tester.getRect(pill), box);
    await end(tester);
  });

  testWidgets('a followed arrival never draws the pill', (tester) async {
    await boot(tester, count: 80, firstUnread: null);
    await openRoom(tester);
    for (var seq = 81; seq <= 83; seq++) {
      transport.arrive([message(seq, text: 'tall\n' * 40)]);
      for (var frame = 0; frame < 3; frame++) {
        await tester.pump();
        expect(pill, findsNothing);
      }
    }
    await end(tester);
  });

  testWidgets('the pill goes down as messages are reached', (tester) async {
    await scrolledUp(tester, up: 60);
    transport.arrive([for (var i = 201; i <= 206; i++) message(i, text: 'new $i\n' * 6)]);
    await tester.pumpAndSettle();
    var count = 6;
    expect(pillSays(count), findsOneWidget);
    final seen = <int>[count];
    for (var i = 0; i < 40 && pill.evaluate().isNotEmpty; i++) {
      await tester.drag(log(tester), const Offset(0, -150));
      await tester.pumpAndSettle();
      final now = [for (var n = 0; n <= count; n++) n].firstWhere((n) => n == 0 ? pill.evaluate().isEmpty : pillSays(n).evaluate().isNotEmpty);
      if (now != count) seen.add(count = now);
    }
    expect(seen, [6, 5, 4, 3, 2, 1, 0]);
    await end(tester);
  });

  // Near: laid out below the screen already. Far: many screens down. Over 198
  // the first new message heads a run; over 200 it is inside one.
  for (final (up, held, many) in const [(60.0, 198, 30), (3000.0, 198, 30), (3000.0, 200, 30), (900.0, 198, 120)]) {
    testWidgets('pressing it, $up px up over $held held, goes to the first new message of $many', (tester) async {
      await scrolledUp(tester, up: up, count: held);
      transport.arrive([for (var i = held + 1; i <= held + many; i++) message(i, author: (i - 1) ~/ 3 % 2 == 1 ? other : them)]);
      await tester.pumpAndSettle();
      expect(find.descendant(of: pill, matching: find.textContaining('NEW')), findsOneWidget);
      printOnFailure('${tester.widget<Text>(find.descendant(of: pill, matching: find.textContaining('NEW'))).data} held ${store.conversation(room)!.messages.length}');
      expect(pillSays(many), findsOneWidget);
      await dwell(tester);
      final reads = sent();

      await tester.tap(pill);
      await tester.pump();
      // At the top of the screen, under the run's header where it starts one.
      final head = held == 198;
      final mark = head ? find.byKey(ValueKey('group-${idOf(held + 1)}')) : find.text('message number ${held + 1}');
      // Inside a run the text sits under its row's 3px of padding.
      final at = tester.getRect(log(tester)).top + (head ? 0 : 3);
      expect(tester.getTopLeft(mark).dy, moreOrLessEquals(at, epsilon: 0.5), reason: 'in the first frame');
      expect(scroll(tester).pixels, greaterThan(0), reason: 'not the bottom');
      expect(sent(), reads, reason: 'the press sends nothing');
      await tester.pumpAndSettle();
      expect(tester.getTopLeft(mark).dy, moreOrLessEquals(at, epsilon: 0.5), reason: 'and stays');
      final left = [for (var n = 1; n < many; n++) n].where((n) => pillSays(n).evaluate().isNotEmpty);
      expect(left, hasLength(1), reason: 'what is now on screen is reached');
      await end(tester);
    });
  }

  testWidgets('pressing it with less than a screen below goes to the bottom, and it leaves', (tester) async {
    await scrolledUp(tester, up: 200);
    transport.arrive([message(201)]);
    await tester.pumpAndSettle();
    await tester.tap(pill);
    await tester.pumpAndSettle();
    expect(find.text('message number 201'), findsOneWidget);
    expect(pill, findsNothing);
    await end(tester);
  });

  testWidgets('a message taller than the screen stays counted until its bottom, and what is above it does not', (tester) async {
    await scrolledUp(tester, up: 60);
    transport.arrive([message(201), message(202), message(203, text: 'tall\n' * 80), message(204)]);
    await tester.pumpAndSettle();
    expect(pillSays(4), findsOneWidget);
    // One leap into the middle of the tall one, over 201 and 202.
    scroll(tester).jumpTo(500);
    await tester.pumpAndSettle();
    final tall = find.textContaining('tall');
    expect(tester.getRect(tall).top, lessThan(tester.getRect(log(tester)).top));
    expect(tester.getRect(tall).bottom, greaterThan(tester.getRect(log(tester)).bottom));
    expect(pillSays(2), findsOneWidget);
    await end(tester);
  });

  testWidgets('your own send goes to the bottom and takes the pill', (tester) async {
    await scrolledUp(tester);
    transport.arrive([message(201)]);
    await tester.pumpAndSettle();
    expect(pillSays(1), findsOneWidget);
    await tester.runAsync(() => store.send(room, 'mine, just now'));
    await tester.pumpAndSettle();
    expect(scroll(tester).pixels, 0);
    expect(pill, findsNothing);
    await end(tester);
  });

  testWidgets('it is a button to assistive technology and to a keyboard', (tester) async {
    final semantics = tester.ensureSemantics();
    await scrolledUp(tester, up: 200);
    transport.arrive([message(201)]);
    await tester.pumpAndSettle();
    expect(
      tester.getSemantics(pill),
      matchesSemantics(label: '1 new message below, go to the first', isButton: true, isFocusable: true, hasTapAction: true, hasFocusAction: true),
    );
    Focus.of(tester.element(find.descendant(of: pill, matching: find.byType(Center)))).requestFocus();
    await tester.pump();
    await tester.sendKeyEvent(LogicalKeyboardKey.enter);
    await tester.pumpAndSettle();
    expect(find.text('message number 201'), findsOneWidget);
    semantics.dispose();
    await end(tester);
  });

  // A row can leave from below the screen: a failed send discarded.
  testWidgets('a scrolled-up reader is not moved when a row below the screen is removed', (tester) async {
    phone(tester);
    final all = [
      for (var i = 1; i <= 60; i++)
        ThreadMessage(id: idOf(i), seq: i, authorId: i.isEven ? them : other, authorName: 'x', at: DateTime.utc(2026, 10, 4, 12, i), mine: false, text: 'message number $i'),
      ThreadMessage(id: 'tail', clientId: 'tail', seq: 0, authorId: me, authorName: 'Ash', at: DateTime.utc(2026, 10, 4, 14), mine: true, text: 'never sent\n' * 4, status: MessageStatus.failed),
    ];
    Widget thread(List<ThreadMessage> messages, {required int unacked}) => MaterialApp(
          theme: catenaryTheme(Brightness.dark),
          home: ThreadScreen(
            conversation: ConversationView(id: room, kind: ConversationKind.group, name: 'r', memberCount: 3, messages: messages, unacked: unacked),
            connection: const ConnectionView.live(),
          ),
        );
    await tester.pumpWidget(thread(all, unacked: 1));
    scroll(tester).jumpTo(600);
    await tester.pumpAndSettle();
    final watched = [for (var i = 60; i > 0; i--) 'message number $i'].firstWhere((text) {
      return find.text(text).evaluate().isNotEmpty && top(tester, text) > 200 && top(tester, text) < 500;
    });
    final was = top(tester, watched);
    await tester.pumpWidget(thread(all.sublist(0, 60), unacked: 0));
    expect(top(tester, watched), was, reason: 'in its first frame');
    await tester.pumpAndSettle();
    expect(top(tester, watched), was);
  });

}
