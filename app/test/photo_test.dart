// A photo in a message (CANT-467): its blurhash before any byte, LOADING with a
// percentage while bytes come down, then the picture, in a block that never
// changes height, and decoded no larger than the size it is painted at.

import 'package:catenary/fixtures.dart' show fixtureHashCool;
import 'package:catenary/store/conversation.dart';
import 'package:catenary/store/picture_source.dart';
import 'package:catenary/theme.dart';
import 'package:catenary/widgets/blurhash.dart';
import 'package:catenary/widgets/photo.dart';
import 'package:catenary/widgets/picture.dart';
import 'package:flutter/foundation.dart';
import 'package:flutter/material.dart';
import 'package:flutter_test/flutter_test.dart';

import 'picture_source_fake.dart';

const url = '/media/photo?kid=1&sig=s';
const size = 2200000;

ImageAttachment photo({int width = 3024, int height = 2016, String? placeholder = fixtureHashCool, String? from = url}) =>
    ImageAttachment(filename: 'IMG_4471.JPG', width: width, height: height, url: from, placeholder: placeholder, bytes: size);

Widget app(PictureSource? source, ImageAttachment image, {bool still = false}) {
  final body = Scaffold(body: Align(alignment: Alignment.topLeft, child: SizedBox(width: 358, child: ImageBlock(image: image))));
  return MaterialApp(
    theme: catenaryTheme(Brightness.dark),
    builder: still ? (context, child) => MediaQuery(data: MediaQuery.of(context).copyWith(disableAnimations: true), child: child!) : null,
    home: source == null ? body : Pictures(source: source, child: body),
  );
}

final picture = find.byType(Image);
final raw = find.descendant(of: picture, matching: find.byType(RawImage));
final box = find.byKey(const ValueKey('photo-box'));
String? loading(WidgetTester tester) {
  final f = find.byKey(const ValueKey('photo-loading'));
  return f.evaluate().isEmpty ? null : tester.widget<Text>(f).data;
}

String footerSize(WidgetTester tester) => tester.widget<Text>(find.byKey(const ValueKey('photo-size'))).data!;
Size row(WidgetTester tester) => tester.getSize(find.byType(ImageBlock));

void main() {
  setUp(() => PaintingBinding.instance.imageCache.clear());

  testWidgets('blurhash before any byte, LOADING with a percentage, then the photo, at one height', (tester) async {
    final source = FakePictures();
    final bytes = await png(tester, 600, 400);
    await tester.pumpWidget(app(source, photo()));
    expect(source.asked.map((a) => a.url), [url], reason: 'the served URL, with no thumbnail variant');
    expect(find.byType(BlurhashFill), findsOneWidget);
    expect(picture, findsNothing);
    expect(loading(tester), 'LOADING · 0%');
    expect(footerSize(tester), '3024×2016');
    final before = row(tester);

    source.asked.single.onProgress!(41, 100);
    await tester.pump();
    expect(loading(tester), 'LOADING · 41%');
    // No declared length: the message's own `bytes` is the whole.
    source.asked.single.onProgress!(size ~/ 2, null);
    await tester.pump();
    expect(loading(tester), 'LOADING · 50%');
    expect(row(tester), before);

    source.asked.single.answer.complete(PictureLoaded(bytes));
    await decoded(tester);
    expect(picture, findsOneWidget);
    expect(tester.widget<RawImage>(raw).image, isNotNull);
    expect(loading(tester), isNull);
    expect(footerSize(tester), '3024×2016 · 2.1 MB');
    expect(row(tester), before);
  });

  testWidgets('a failed photo keeps its blurhash, at the same height, with nothing added', (tester) async {
    for (final permanent in [false, true]) {
      final source = FakePictures();
      await tester.pumpWidget(app(source, photo()));
      final before = row(tester);
      source.asked.single.answer.complete(PictureNotLoaded(permanent: permanent));
      await tester.pump();
      expect(find.byType(BlurhashFill), findsOneWidget);
      expect(picture, findsNothing);
      expect(loading(tester), isNull);
      expect(footerSize(tester), '3024×2016');
      expect(find.descendant(of: find.byType(ImageBlock), matching: find.byType(Text)), findsNWidgets(2), reason: 'filename and size only');
      expect(row(tester), before);
      source.again.value++;
      await tester.pump();
      expect(source.asked.length, permanent ? 1 : 2);
      await tester.pumpWidget(const SizedBox());
    }
  });

  testWidgets('a photo the device holds says no LOADING', (tester) async {
    final source = FakePictures()..held.add(url);
    await tester.pumpWidget(app(source, photo()));
    expect(source.asked.length, 1);
    expect(loading(tester), isNull);
  });

  testWidgets('bytes that are no picture are forgotten, and the blurhash stays', (tester) async {
    final source = FakePictures();
    await tester.pumpWidget(app(source, photo()));
    source.asked.single.answer.complete(PictureLoaded(Uint8List.fromList([1, 2, 3, 4])));
    await decoded(tester);
    expect(source.forgotten, [url]);
    expect(find.byType(BlurhashFill), findsOneWidget);
  });

  testWidgets('no hash is a flat plane, still loading; no URL is the fixtures\' placeholder', (tester) async {
    final source = FakePictures();
    await tester.pumpWidget(app(source, photo(placeholder: null), still: true));
    expect(find.byType(BlurhashFill), findsNothing);
    expect(find.text('PHOTO'), findsNothing);
    expect(source.asked.length, 1);
    await tester.pumpWidget(const SizedBox());
    await tester.pumpWidget(app(source, photo(from: null)));
    expect(find.text('PHOTO'), findsOneWidget);
    expect(source.asked.length, 1, reason: 'nothing to ask for');
  });

  testWidgets('the block is capped at 320 tall', (tester) async {
    await tester.pumpWidget(app(null, photo(width: 1000, height: 3000)));
    expect(tester.getSize(box).height, photoMaxHeight);
  });

  group('Full size', () {
    for (final (name, width, height, expected) in [
      ('3:2', 1200, 800, (356, 238)),
      // A portrait photo in the 320 cap: covered by its width.
      ('1:2', 600, 1200, (356, 712)),
      // A panorama is shallower than its box only by rounding: not upscaled.
      ('3:1', 1500, 500, (356, 119)),
      ('small', 90, 60, (90, 60)),
    ]) {
      testWidgets('$name is decoded no larger than its painted cover size', (tester) async {
        tester.view.devicePixelRatio = 1;
        addTearDown(tester.view.resetDevicePixelRatio);
        final source = FakePictures();
        final bytes = await png(tester, width, height);
        await tester.pumpWidget(app(source, photo(width: width, height: height)));
        source.asked.single.answer.complete(PictureLoaded(bytes));
        await decoded(tester);
        final drawn = tester.widget<RawImage>(raw).image!;
        expect(drawn.width, closeTo(expected.$1, 3), reason: '$name width');
        expect(drawn.height, closeTo(expected.$2, 3), reason: '$name height');
      });
    }
  });
}
