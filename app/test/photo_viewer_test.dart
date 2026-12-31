// The full-screen photo (CANT-477, M-VIEW-01 and M-VIEW-02): opened from a
// loaded photo in a thread, with who sent it, where and when above and the file
// strip below; a tap hides and shows the bars; a double tap or a pinch zooms and
// a zoomed photo pans; ✕ and system back return to the same place in the
// thread; and nothing is asked of the network for a photo already held.

import 'package:catenary/store/connection.dart';
import 'package:catenary/store/conversation.dart';
import 'package:catenary/store/picture_source.dart' show PictureLoaded;
import 'package:catenary/theme.dart';
import 'package:catenary/thread.dart';
import 'package:catenary/widgets/photo_viewer.dart';
import 'package:catenary/widgets/picture.dart';
import 'package:flutter/material.dart';
import 'package:flutter_test/flutter_test.dart';

import 'picture_source_fake.dart';

const url = '/media/photo?kid=1&sig=s';

ConversationView room(List<ThreadMessage> messages) =>
    ConversationView(id: 'c', kind: ConversationKind.group, name: 'Kitchen Table', memberCount: 7, messages: messages);

List<ThreadMessage> messages() => [
  for (var i = 1; i <= 30; i++)
    ThreadMessage(
      id: 'm$i',
      seq: i,
      authorId: 'a',
      authorName: 'Nadia Okonkwo',
      at: DateTime(2026, 10, 4, 9, i),
      mine: false,
      text: 'message number $i',
    ),
  ThreadMessage(
    id: 'p',
    seq: 31,
    authorId: 'b',
    authorName: 'Ilse Marchetti',
    at: DateTime(2026, 10, 4, 14, 12),
    mine: false,
    image: const ImageAttachment(filename: 'IMG_4471.JPG', width: 3024, height: 2016, url: url, bytes: 2200000),
  ),
];

Widget app(FakePictures source) => MaterialApp(
  theme: catenaryTheme(Brightness.dark),
  home: Pictures(
    source: source,
    child: ThreadScreen(conversation: room(messages()), connection: const ConnectionView.live()),
  ),
);

final open = find.byKey(const ValueKey('photo-open'));
final viewer = find.byType(PhotoViewer);
final surface = find.byKey(const ValueKey('viewer-photo'));

double bars(WidgetTester tester) => tester
    .widget<AnimatedOpacity>(find.ancestor(of: find.byKey(const ValueKey('viewer-sender')), matching: find.byType(AnimatedOpacity)).first)
    .opacity;

double scale(WidgetTester tester) =>
    tester.widget<InteractiveViewer>(find.byType(InteractiveViewer)).transformationController!.value.getMaxScaleOnAxis();

double offset(WidgetTester tester) =>
    tester.state<ScrollableState>(find.descendant(of: find.byType(ThreadScreen), matching: find.byType(Scrollable)).first).position.pixels;

/// The thread, with its photo loaded and the viewer opened.
Future<FakePictures> opened(WidgetTester tester) async {
  final source = FakePictures();
  final bytes = await png(tester, 600, 400);
  await tester.pumpWidget(app(source));
  source.asked.single.answer.complete(PictureLoaded(bytes));
  await decoded(tester);
  await tester.tap(open);
  await tester.pumpAndSettle();
  return source;
}

void main() {
  setUp(() => PaintingBinding.instance.imageCache.clear());

  testWidgets('a photo that has not loaded opens nothing', (tester) async {
    final source = FakePictures();
    await tester.pumpWidget(app(source));
    expect(open, findsNothing);
    await tester.tap(find.byKey(const ValueKey('photo-box')));
    await tester.pump();
    expect(viewer, findsNothing);
  });

  testWidgets('a loaded photo opens with the sender, the conversation and time above and the file strip below', (tester) async {
    await opened(tester);
    expect(viewer, findsOneWidget);
    expect(tester.widget<Text>(find.byKey(const ValueKey('viewer-sender'))).data, 'Ilse Marchetti');
    expect(tester.widget<Text>(find.byKey(const ValueKey('viewer-where'))).data, 'KITCHEN TABLE · 14:12');
    expect(tester.widget<Text>(find.byKey(const ValueKey('viewer-file'))).data, 'IMG_4471.JPG');
    expect(tester.widget<Text>(find.byKey(const ValueKey('viewer-size'))).data, '3024×2016 · 2.1 MB');
    expect(tester.getSize(find.byKey(const ValueKey('viewer-close'))), const Size(44, 44));
    expect(find.byType(RawImage), findsWidgets);
  });

  testWidgets('opening a photo asks the source for nothing, held or not, and nothing is forgotten', (tester) async {
    final source = await opened(tester);
    expect(source.asked.length, 1, reason: 'the thread\'s own load, and no second request from the viewer');
    expect(source.forgotten, isEmpty);
    expect(source.retried, isEmpty);
  });

  testWidgets('a tap hides the bars and the next brings them back', (tester) async {
    await opened(tester);
    expect(bars(tester), 1);
    await tester.tap(surface);
    await tester.pump(const Duration(milliseconds: 400));
    await tester.pumpAndSettle();
    expect(bars(tester), 0);
    // Gone, they take no tap: the close button under a hidden bar does nothing.
    await tester.tapAt(tester.getCenter(find.byKey(const ValueKey('viewer-close'))));
    await tester.pumpAndSettle();
    expect(viewer, findsOneWidget);
    await tester.tap(surface);
    await tester.pumpAndSettle();
    expect(bars(tester), 1);
  });

  testWidgets('a double tap zooms about the finger, a zoomed photo pans, and a second double tap zooms out', (tester) async {
    await opened(tester);
    expect(scale(tester), 1);
    final at = tester.getCenter(surface) + const Offset(60, 30);
    await tester.tapAt(at);
    await tester.pump(const Duration(milliseconds: 50));
    await tester.tapAt(at);
    await tester.pumpAndSettle();
    expect(scale(tester), greaterThanOrEqualTo(photoViewerDoubleTapScale));
    final zoomed = scale(tester);

    final before = tester.widget<InteractiveViewer>(find.byType(InteractiveViewer)).transformationController!.value.getTranslation();
    await tester.drag(surface, const Offset(-40, -20));
    await tester.pumpAndSettle();
    final after = tester.widget<InteractiveViewer>(find.byType(InteractiveViewer)).transformationController!.value.getTranslation();
    expect(after.x, lessThan(before.x));
    expect(after.y, lessThan(before.y));
    expect(scale(tester), zoomed);

    await tester.tapAt(at);
    await tester.pump(const Duration(milliseconds: 50));
    await tester.tapAt(at);
    await tester.pumpAndSettle();
    expect(scale(tester), 1);
  });

  testWidgets('a zoomed photo cannot be panned off, and a tap anywhere zooms onto the photo', (tester) async {
    await opened(tester);
    final view = tester.getSize(surface);
    final ratio = 3024 / 2016;
    final photo = Size(view.width, view.width / ratio);
    Matrix4 m() => tester.widget<InteractiveViewer>(find.byType(InteractiveViewer)).transformationController!.value;
    // Near the top of the screen, well off the photo's own middle.
    final at = tester.getTopLeft(surface) + Offset(view.width / 2, 120);
    await tester.tapAt(at);
    await tester.pump(const Duration(milliseconds: 50));
    await tester.tapAt(at);
    await tester.pumpAndSettle();
    final s = scale(tester);
    final top = (view.height - photo.height) / 2;
    // The photo covers the screen's whole height, whatever was tapped.
    expect(s * top + m().getTranslation().y, lessThanOrEqualTo(0.01));
    expect(s * (top + photo.height) + m().getTranslation().y, greaterThanOrEqualTo(view.height - 0.01));
    for (final far in const [Offset(-4000, -4000), Offset(4000, 4000)]) {
      await tester.fling(surface, far, 3000);
      await tester.pumpAndSettle();
      final t = m().getTranslation();
      expect(s * top + t.y, lessThanOrEqualTo(0.01), reason: 'the photo\'s top edge is not below the screen\'s');
      expect(s * (top + photo.height) + t.y, greaterThanOrEqualTo(view.height - 0.01), reason: 'nor its bottom above');
      expect(t.x, lessThanOrEqualTo(0.01));
      expect(s * view.width + t.x, greaterThanOrEqualTo(view.width - 0.01));
    }
  });

  testWidgets('a pinch zooms', (tester) async {
    await opened(tester);
    final c = tester.getCenter(surface);
    final a = await tester.startGesture(c - const Offset(20, 0), pointer: 1);
    final b = await tester.startGesture(c + const Offset(20, 0), pointer: 2);
    await a.moveBy(const Offset(-60, 0));
    await b.moveBy(const Offset(60, 0));
    await tester.pump();
    await a.up();
    await b.up();
    await tester.pumpAndSettle();
    expect(scale(tester), greaterThan(1.5));
    expect(scale(tester), lessThanOrEqualTo(photoViewerMaxScale));
  });

  testWidgets('✕ closes it', (tester) async {
    await opened(tester);
    await tester.tap(find.byKey(const ValueKey('viewer-close')));
    await tester.pumpAndSettle();
    expect(viewer, findsNothing);
    expect(open, findsOneWidget);
  });

  testWidgets('system back closes it, and the scroll position of the thread is the one it had', (tester) async {
    final source = FakePictures();
    final bytes = await png(tester, 600, 400);
    await tester.pumpWidget(app(source));
    source.asked.single.answer.complete(PictureLoaded(bytes));
    await decoded(tester);
    // Reverse list: the photo is the newest, at the bottom. Scroll up a little
    // so the photo is still on screen, then open it.
    tester
        .state<ScrollableState>(find.descendant(of: find.byType(ThreadScreen), matching: find.byType(Scrollable)).first)
        .position
        .jumpTo(40);
    await tester.pumpAndSettle();
    final before = offset(tester);
    expect(before, 40);
    await tester.tap(open);
    await tester.pumpAndSettle();
    expect(viewer, findsOneWidget);
    await tester.binding.handlePopRoute();
    await tester.pumpAndSettle();
    expect(viewer, findsNothing);
    expect(offset(tester), before);
    expect(find.text('message number 30'), findsOneWidget);
  });
}
