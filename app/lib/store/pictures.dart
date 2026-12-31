// A session's pictures (CANT-465): the cache, and behind it the fetcher. This
// is what a widget's picture comes from; the widgets reach it through
// `AppStore.loadPicture`.

import 'package:catenary_client/catenary_client.dart';
import 'package:flutter/foundation.dart';

import 'picture_cache.dart';

/// Where a session keeps its pictures, under the app's cache directory.
String picturesDirectory(String cacheDirectory) => '$cacheDirectory/pictures';

/// What a picture load came to.
sealed class PictureLoad {
  const PictureLoad();
}

final class PictureLoaded extends PictureLoad {
  const PictureLoaded(this.bytes);

  /// The file as the server serves it, still encoded.
  final Uint8List bytes;
}

/// No picture: the blurhash stays.
final class PictureNotLoaded extends PictureLoad {
  const PictureNotLoaded({this.permanent = false});

  /// Asking for this URL again cannot help. When false, the store says when to
  /// ask again (`AppStore.pictureRetry`).
  final bool permanent;
}

/// Bytes so far, and the whole length where the server declared one.
typedef PictureProgress = void Function(int received, int? total);

final class SessionPictures {
  SessionPictures(this._fetcher, this._cache);

  final MediaFetcher _fetcher;

  /// Null where there is nowhere to keep them.
  final PictureCache? _cache;
  var _closed = false;

  /// Whether [servedUrl]'s picture is on the device.
  bool holds(String servedUrl, {bool thumb = false}) {
    final ref = _fetcher.ref(servedUrl, thumb: thumb);
    final name = ref == null ? null : pictureFileName(ref.key, thumb: thumb);
    return name != null && (_cache?.has(name) ?? false);
  }

  /// [servedUrl] is the wire's own, `/media/...`. A picture held is returned
  /// with no request.
  Future<PictureLoad> load(String servedUrl, {bool thumb = false, PictureProgress? onProgress}) async {
    final ref = _fetcher.ref(servedUrl, thumb: thumb);
    if (ref == null) return const PictureNotLoaded(permanent: true);
    if (_closed) return const PictureNotLoaded();
    final name = pictureFileName(ref.key, thumb: thumb);
    final held = name == null ? null : _cache?.read(name);
    if (held != null) return PictureLoaded(held);
    switch (await _fetcher.fetch(ref, onProgress: onProgress)) {
      case MediaFetched(:final bytes):
        // A download that finishes after its session ended leaves nothing.
        if (_closed) return const PictureNotLoaded();
        if (name != null) _cache?.write(name, bytes);
        return PictureLoaded(bytes);
      case MediaFailed(:final why):
        return PictureNotLoaded(permanent: why == MediaFailure.gone);
    }
  }

  /// The bytes would not decode: they are dropped and not fetched again.
  void forget(String servedUrl, {bool thumb = false}) {
    final ref = _fetcher.ref(servedUrl, thumb: thumb);
    if (ref == null) return;
    _fetcher.giveUp(ref);
    final name = pictureFileName(ref.key, thumb: thumb);
    if (name != null) _cache?.remove(name);
  }

  /// A person pressed RETRY on [servedUrl]: it is asked for again, whatever
  /// failed it before, permanent or not.
  void retry(String servedUrl, {bool thumb = false}) {
    final ref = _fetcher.ref(servedUrl, thumb: thumb);
    if (ref != null) _fetcher.retry(ref);
  }

  void retryFailed() => _fetcher.retryFailed();

  bool pairMoved() => _fetcher.pairMoved();

  void close() {
    _closed = true;
    _fetcher.close();
    _cache?.close();
  }
}
