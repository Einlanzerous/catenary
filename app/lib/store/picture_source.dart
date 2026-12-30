// Where a widget's picture comes from (CANT-466): what `AppStore` offers of a
// session's pictures, and the whole of what a picture widget may ask. A test
// hands the widgets its own.

import 'package:flutter/foundation.dart';

import 'pictures.dart';

export 'pictures.dart' show PictureLoad, PictureLoaded, PictureNotLoaded, PictureProgress;

abstract interface class PictureSource {
  /// Whether [url]'s picture is on the device, so loading it downloads
  /// nothing.
  bool holds(String url);

  /// `AppStore.loadPicture`.
  Future<PictureLoad> load(String url, {PictureProgress? onProgress});

  /// `AppStore.forgetPicture`.
  Future<void> forget(String url);

  /// `AppStore.pictureRetry`.
  Listenable get retry;

  /// `AppStore.pictureScope`.
  Object? get scope;
}
