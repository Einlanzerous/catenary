// A picture source a test drives: it records what was asked, and answers when
// the test says so.

import 'dart:async';
import 'dart:ui' as ui;

import 'package:catenary/store/picture_source.dart';
import 'package:flutter/foundation.dart';
import 'package:flutter/painting.dart';
import 'package:flutter_test/flutter_test.dart';

final class Asked {
  Asked(this.url, this.onProgress);

  final String url;
  final PictureProgress? onProgress;
  final answer = Completer<PictureLoad>();
}

final class FakePictures implements PictureSource {
  final asked = <Asked>[];
  final forgotten = <String>[];
  final held = <String>{};
  final again = ValueNotifier<int>(0);

  @override
  Object? scope = Object();

  @override
  bool holds(String url) => held.contains(url);

  @override
  Future<PictureLoad> load(String url, {PictureProgress? onProgress}) {
    final a = Asked(url, onProgress);
    asked.add(a);
    return a.answer.future;
  }

  @override
  Future<void> forget(String url) async => forgotten.add(url);

  @override
  bool offline = false;

  final retried = <String>[];

  @override
  Future<void> retryPicture(String url) async => retried.add(url);

  @override
  Listenable get retry => again;
}

/// A PNG of [width]×[height], made up.
Future<Uint8List> png(WidgetTester tester, int width, int height) async => (await tester.runAsync(() async {
      final recorder = ui.PictureRecorder();
      Canvas(recorder).drawRect(Rect.fromLTWH(0, 0, width.toDouble(), height.toDouble()), Paint()..color = const Color(0xFF4A6470));
      final image = await recorder.endRecording().toImage(width, height);
      final data = await image.toByteData(format: ui.ImageByteFormat.png);
      image.dispose();
      return data!.buffer.asUint8List();
    }))!;

/// Lets a decode, which runs outside the test's clock, finish and be drawn.
Future<void> decoded(WidgetTester tester) async {
  for (var i = 0; i < 3; i++) {
    await tester.runAsync(() => Future<void>.delayed(const Duration(milliseconds: 40)));
    await tester.pump();
  }
  await tester.pump(const Duration(milliseconds: 200));
}
