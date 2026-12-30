// A link card's image, loaded (CANT-466): asked for at the served URL, drawn
// over the blurhash in a row that never changes height, decoded to the size it
// is painted at, and not asked for again except when the source says so.

import 'dart:io';

import 'package:catenary/fixtures.dart' show fixtureHashCool;
import 'package:catenary/main.dart';
import 'package:catenary/store/address.dart';
import 'package:catenary/store/app_store.dart';
import 'package:catenary/store/open_conversation.dart';
import 'package:catenary/store/session.dart';
import 'package:catenary_client/catenary_client.dart';
import 'package:catenary_wire/catenary_wire.dart' as wire;
import 'package:catenary/store/conversation.dart';
import 'package:catenary/store/picture_source.dart';
import 'package:catenary/theme.dart';
import 'package:catenary/widgets/blurhash.dart';
import 'package:catenary/widgets/link_card.dart';
import 'package:catenary/widgets/photo.dart';
import 'package:catenary/widgets/picture.dart';
import 'package:flutter/foundation.dart';
import 'package:flutter/material.dart';
import 'package:flutter_test/flutter_test.dart';

import 'app_store_test.dart' show credential, direct, me, projection;
import 'picture_source_fake.dart';

final class _DeadSocket implements WebSocketLike {
  @override
  void Function()? onOpen;
  @override
  void Function(Object? data)? onMessage;
  @override
  void Function(int? code)? onClose;

  @override
  void send(String data) => throw StateError('never open');

  @override
  void close([int? code, String? reason]) {}
}

const url = '/media/og?kid=1&sig=s';

LinkPreviewView card({int width = 1200, int height = 800, String? imageUrl = url}) => LinkPreviewView(
      url: 'https://switchyard.zerogravity.industries/dashboard',
      title: 'Switchyard — Dashboard',
      imageUrl: imageUrl,
      imageWidth: width,
      imageHeight: height,
      placeholder: fixtureHashCool,
    );

Widget app(PictureSource? source, LinkPreviewView link) {
  final body = Scaffold(body: Align(alignment: Alignment.topLeft, child: SizedBox(width: 358, child: LinkCard(link: link, ground: Colors.black))));
  return MaterialApp(theme: catenaryTheme(Brightness.dark), home: source == null ? body : Pictures(source: source, child: body));
}

Finder get picture => find.descendant(of: find.byKey(const ValueKey('link-card-image')), matching: find.byType(Image));
Size rowSize(WidgetTester tester) => tester.getSize(find.byType(LinkCard));

void main() {
  setUp(() => PaintingBinding.instance.imageCache.clear());

  testWidgets('a card with an image requests it and draws it over the blurhash, at the same height', (tester) async {
    final source = FakePictures();
    final bytes = await png(tester, 1200, 800);
    await tester.pumpWidget(app(source, card()));
    expect(source.asked.map((a) => a.url), [url], reason: 'the served URL, with no thumbnail variant');
    expect(find.byType(BlurhashFill), findsOneWidget);
    expect(picture, findsNothing);
    final before = rowSize(tester);

    source.asked.single.answer.complete(PictureLoaded(bytes));
    await decoded(tester);
    expect(picture, findsOneWidget);
    expect(tester.widget<RawImage>(find.descendant(of: picture, matching: find.byType(RawImage))).image, isNotNull);
    expect(find.byType(BlurhashFill), findsOneWidget, reason: 'it is drawn over, not swapped out');
    expect(rowSize(tester), before);
  });

  testWidgets('a fetch that fails leaves the blurhash at the same height, and is asked again only when told', (tester) async {
    final source = FakePictures();
    await tester.pumpWidget(app(source, card()));
    final before = rowSize(tester);
    source.asked.single.answer.complete(const PictureNotLoaded());
    await tester.pump();
    expect(picture, findsNothing);
    expect(find.byType(BlurhashFill), findsOneWidget);
    expect(rowSize(tester), before);

    // A rebuild, as any change to the conversation causes, asks nothing.
    await tester.pumpWidget(app(source, card()));
    await tester.pump(const Duration(seconds: 30));
    expect(source.asked.length, 1);
    source.again.value++;
    expect(source.asked.length, 2);
  });

  testWidgets('a permanent failure is never asked for again', (tester) async {
    final source = FakePictures();
    await tester.pumpWidget(app(source, card()));
    source.asked.single.answer.complete(const PictureNotLoaded(permanent: true));
    await tester.pump();
    source.again.value++;
    await tester.pump();
    expect(source.asked.length, 1);
  });

  testWidgets('bytes that are no picture are forgotten, and the blurhash stays', (tester) async {
    final source = FakePictures();
    await tester.pumpWidget(app(source, card()));
    final before = rowSize(tester);
    source.asked.single.answer.complete(PictureLoaded(Uint8List.fromList([1, 2, 3, 4])));
    await decoded(tester);
    expect(source.forgotten, [url]);
    expect(rowSize(tester), before);
    expect(find.byType(BlurhashFill), findsOneWidget);
    source.again.value++;
    await tester.pump();
    expect(source.asked.length, 1);
  });

  testWidgets('a new session loads again: nothing decoded under the old one is reused', (tester) async {
    final source = FakePictures();
    final bytes = await png(tester, 60, 40);
    await tester.pumpWidget(app(source, card()));
    source.asked.single.answer.complete(PictureLoaded(bytes));
    await decoded(tester);
    source.scope = Object();
    await tester.pumpWidget(app(source, card()));
    expect(source.asked.length, 2);
  });

  testWidgets('a card without a URL, or a screen with no source, asks for nothing and keeps the blurhash', (tester) async {
    final source = FakePictures();
    await tester.pumpWidget(app(source, card(imageUrl: null)));
    expect(source.asked, isEmpty);
    await tester.pumpWidget(app(null, card()));
    expect(find.byType(BlurhashFill), findsOneWidget);
    expect(picture, findsNothing);
  });

  testWidgets('in the app, a thread\'s card and photo are fetched with this device\'s credential', (tester) async {
    tester.view.physicalSize = const Size(390, 844);
    tester.view.devicePixelRatio = 1;
    addTearDown(tester.view.reset);
    final dir = Directory.systemTemp.createTempSync('catenary-card-');
    final cache = Directory.systemTemp.createTempSync('catenary-card-cache-');
    addTearDown(() {
      dir.deleteSync(recursive: true);
      cache.deleteSync(recursive: true);
    });
    final bytes = await png(tester, 120, 80);
    final requests = <MediaExchange>[];
    final store = AppStore(SessionSeams(
      directory: dir.path,
      cacheDirectory: cache.path,
      lifecycle: ManualLifecycle(),
      connect: (url, protocols) => _DeadSocket(),
      fetch: (_) async => const HttpAnswer(503, ''),
      mediaFetch: (x) async {
        requests.add(x);
        return MediaAnswer(200, bytes, const {'content-type': 'image/png'});
      },
    ));
    await tester.runAsync(() async {
      final credentials = openCredentialStore(dir.path);
      await enrollCredential(credentials, inProcessLock(), credential());
      credentials.close();
      writeAddress(dir.path, 'https://chat.example.com');
      final journal = SqliteJournal.open('${dir.path}/$journalFileName');
      final p = projection();
      await journal.applyPage(
        wire.SyncResponse(
          logSeq: 900,
          messages: [
            wire.Message(
              id: 'dddddddd-dddd-4ddd-8ddd-dddddddddddd',
              seq: 90,
              logSeq: 900,
              conversationId: direct,
              authorId: me,
              at: '2026-10-04T12:00:00.000Z',
              state: wire.DeliveryState.sent,
              text: 'https://a.example/x',
              attachments: const [
                wire.ImageAttachment(url: '/media/photo?kid=1&sig=s', filename: 'IMG_4471.JPG', width: 120, height: 80, bytes: 5000, placeholder: fixtureHashCool),
                wire.LinkAttachment(url: 'https://a.example/x', title: 'A page', imageUrl: url, imageWidth: 120, imageHeight: 80, imagePlaceholder: fixtureHashCool),
              ],
            ),
          ],
          conversations: p.conversations,
          users: p.users.values.toList(),
          hasMore: false,
          serverTime: '2026-10-04T12:05:00.000Z',
        ),
        Faults.none,
      );
      journal.close();
      writeOpenConversation(dir.path, me, direct);
      await store.start();
    });

    await tester.pumpWidget(CatenaryApp(initialMode: ThemeMode.dark, store: store));
    await tester.pump();
    await decoded(tester);
    expect(requests.map((x) => '${x.url}'), unorderedEquals(['https://chat.example.com/device-media/og?kid=1&sig=s', 'https://chat.example.com/device-media/photo?kid=1&sig=s']));
    expect(requests.map((x) => x.headers['Authorization']).toSet(), {'Bearer ${credential().accessToken}'});
    expect(picture, findsOneWidget);
    expect(find.descendant(of: find.descendant(of: find.byType(ImageBlock), matching: find.byType(Image)), matching: find.byType(RawImage)), findsOneWidget);
    expect(find.text('120×80 · 0.0 MB'), findsOneWidget);

    await tester.pumpWidget(const SizedBox());
    await tester.runAsync(() async => store.dispose());
  });

  group('Full size', () {
    for (final (name, width, height, expected) in [
      // 356 wide inside the border; 358/1200×800 = 238.67 tall.
      ('3:2', 1200, 800, (358, 239)),
      // A 3:1 image in a box clamped to 2:1 paints wider than the box.
      ('3:1', 3000, 1000, (538, 179)),
      // Smaller than what it is painted at: decoded as it is.
      ('small', 90, 60, (90, 60)),
    ]) {
      testWidgets('$name is decoded no larger than its painted cover size', (tester) async {
        tester.view.devicePixelRatio = 1;
        addTearDown(tester.view.resetDevicePixelRatio);
        final source = FakePictures();
        final bytes = await png(tester, width, height);
        await tester.pumpWidget(app(source, card(width: width, height: height)));
        source.asked.single.answer.complete(PictureLoaded(bytes));
        await decoded(tester);
        final raw = tester.widget<RawImage>(find.descendant(of: picture, matching: find.byType(RawImage))).image!;
        expect(raw.width, closeTo(expected.$1, 3), reason: '$name width');
        expect(raw.height, closeTo(expected.$2, 2), reason: '$name height');
        final box = tester.getSize(find.byKey(const ValueKey('link-card-image')));
        expect(raw.width >= box.width - 3 || raw.width == width, isTrue, reason: 'not upscaled to cover');
        expect(raw.height >= box.height - 2 || raw.height == height, isTrue);
      });
    }
  });
}
