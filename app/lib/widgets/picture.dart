// A wire picture, loaded (CANT-466): from the store, with this device's
// credential, when the widget that shows it is built. [Pictures] says where
// from; with none above, as on the specimen screens, nothing is asked for and
// the blurhash is what shows.
//
// NOTHING HERE RETRIES ON ITS OWN. A picture that did not load is asked for
// again only when the source says so (`PictureSource.retry`), and one it says
// is permanent is never asked for again. Any network is used (CANT-449
// ruling 6).

import 'dart:math' as math;
import 'dart:ui' as ui;

import 'package:flutter/foundation.dart';
import 'package:flutter/widgets.dart';

import '../store/picture_source.dart';

class Pictures extends InheritedWidget {
  const Pictures({super.key, required this.source, required super.child});

  final PictureSource source;

  static PictureSource? maybeOf(BuildContext context) => context.dependOnInheritedWidgetOfExactType<Pictures>()?.source;

  @override
  bool updateShouldNotify(Pictures old) => old.source != source;
}

/// A fetched picture's bytes as an image. Its identity is the session and the
/// URL, not the bytes, so what is already decoded is found again and nothing
/// decoded under one session is found under another.
@immutable
class PictureImage extends ImageProvider<PictureImage> {
  const PictureImage({required this.scope, required this.url, required this.bytes});

  final Object? scope;
  final String url;
  final Uint8List bytes;

  @override
  Future<PictureImage> obtainKey(ImageConfiguration configuration) => SynchronousFuture(this);

  @override
  ImageStreamCompleter loadImage(PictureImage key, ImageDecoderCallback decode) => MultiFrameImageStreamCompleter(
        codec: ui.ImmutableBuffer.fromUint8List(key.bytes).then((buffer) => decode(buffer)),
        scale: 1,
      );

  @override
  bool operator ==(Object other) => other is PictureImage && identical(other.scope, scope) && other.url == url;

  @override
  int get hashCode => Object.hash(identityHashCode(scope), url);

  /// Never the URL, which carries a signature.
  @override
  String toString() => 'PictureImage(${bytes.length} bytes)';
}

/// [image] decoded no larger than it is painted when it covers [box] (CANT-449
/// ruling 3): the stored [width] and [height] scaled to cover, in device
/// pixels. `BoxFit.cover` paints a picture wider or taller than its box, and it
/// is that painted size that is decoded, so nothing is stretched; a picture
/// smaller than that is decoded as it is.
ImageProvider coverSized(ImageProvider image, {required Size box, required int width, required int height, required double devicePixelRatio}) {
  final scale = math.max(box.width / width, box.height / height);
  final painted = (width * scale * devicePixelRatio).ceil();
  // `ResizeImage` never scales up.
  return ResizeImage(image, width: math.max(1, painted));
}

/// Bytes of a download so far, and the whole length where it was declared.
typedef PictureDownload = ({int received, int? total});

/// What there is of one picture now.
final class PictureState {
  const PictureState({this.image, this.download, required this.broken});

  /// The picture, once its bytes are here. Drawn by the caller, through
  /// [coverSized].
  final ImageProvider? image;

  /// Set while the picture is being downloaded, and only then: a picture the
  /// device holds has none.
  final PictureDownload? download;

  /// [image] would not decode: it is dropped and not fetched again.
  final VoidCallback broken;
}

/// Loads the picture at [url] and builds what there is of it. A null [url]
/// loads nothing.
class PictureBuilder extends StatefulWidget {
  const PictureBuilder({super.key, required this.url, required this.builder});

  final String? url;
  final Widget Function(BuildContext context, PictureState state) builder;

  @override
  State<PictureBuilder> createState() => _PictureBuilderState();
}

class _PictureBuilderState extends State<PictureBuilder> {
  PictureSource? _source;
  Listenable? _retry;
  Object? _scope;
  String? _url;

  ImageProvider? _image;
  PictureDownload? _download;
  var _loading = false;
  var _over = false;

  /// Which picture an answer is for: it moves when the URL or the session does.
  var _generation = 0;

  @override
  void didChangeDependencies() {
    super.didChangeDependencies();
    _source = Pictures.maybeOf(context);
    _sync();
  }

  @override
  void didUpdateWidget(PictureBuilder old) {
    super.didUpdateWidget(old);
    _sync();
  }

  @override
  void dispose() {
    _retry?.removeListener(_again);
    super.dispose();
  }

  void _sync() {
    final source = _source;
    if (_retry != source?.retry) {
      _retry?.removeListener(_again);
      _retry = source?.retry;
      _retry?.addListener(_again);
    }
    if (_url == widget.url && identical(_scope, source?.scope)) return;
    _url = widget.url;
    _scope = source?.scope;
    _generation++;
    _image = null;
    _download = null;
    _loading = false;
    _over = false;
    _load();
  }

  void _again() {
    if (!mounted || _image != null || _loading || _over) return;
    setState(_load);
  }

  /// Starts a load. Called where a build follows: it sets no state itself
  /// until the answer.
  void _load() {
    final source = _source;
    final url = _url;
    if (source == null || url == null) return;
    final generation = _generation;
    bool current() => mounted && generation == _generation;
    _loading = true;
    final held = source.holds(url);
    _download = held ? null : (received: 0, total: null);
    source.load(url, onProgress: (received, total) {
      if (current() && !held) setState(() => _download = (received: received, total: total));
    }).then((result) {
      if (!current()) return;
      setState(() {
        _loading = false;
        _download = null;
        switch (result) {
          case PictureLoaded(:final bytes):
            _image = PictureImage(scope: _scope, url: url, bytes: bytes);
          case PictureNotLoaded(:final permanent):
            _over = permanent;
        }
      });
    });
  }

  void _broken() {
    final url = _url;
    if (_over || url == null) return;
    _over = true;
    _source?.forget(url);
  }

  @override
  Widget build(BuildContext context) => widget.builder(context, PictureState(image: _image, download: _download, broken: _broken));
}
