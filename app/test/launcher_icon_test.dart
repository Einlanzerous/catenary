// CANT-404 — the launcher icon is the logomark in Android resources, where no
// Dart token reaches. This holds its two colors to the dark theme's.

import 'dart:io';

import 'package:catenary/tokens.dart';
import 'package:flutter/material.dart';
import 'package:flutter_test/flutter_test.dart';

void main() {
  test('the launcher icon is painted in the logomark tokens', () {
    final xml = File('android/app/src/main/res/values/ic_launcher_colors.xml').readAsStringSync();
    Color color(String name) {
      final hex = RegExp('<color name="$name">#([0-9A-F]{6})</color>').firstMatch(xml)![1]!;
      return Color(0xFF000000 | int.parse(hex, radix: 16));
    }

    expect(color('ic_launcher_tile'), CatenaryTokens.dark.accentMark);
    expect(color('ic_launcher_cut'), CatenaryTokens.dark.surfaceBase);
  });
}
