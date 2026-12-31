// A photo, full screen (CANT-477), built to the mobile canvas: `Catenary
// Mobile.dc.html`, section 08, M-VIEW-01 and M-VIEW-02.
//
//   top      ✕ (44), the sender, and `CONVERSATION · 14:12` in mono
//   middle   the photo, on the page black, in the viewer's whole height
//   bottom   the file strip: filename, `3024×2016 · 2.1 MB`
//
// A tap hides the bars and the next brings them back (M18); pinch or a double
// tap zooms and a zoomed photo pans. ✕ and system back are the route's own pop,
// so the thread under it is where it was. Save, share and swiping between
// photos are not drawn and not here.
//
// The photo is the one the thread already loaded: the thread hands over its
// image provider, so opening asks the source for nothing, held or not, and a
// cache that has since lost the file cannot leave the viewer with a blur. It is
// decoded at its own size, capped on its long side, and not at the thread's
// cover size.
//
// NO SPRING. The zoom is set, not animated, panning stops with the friction
// `InteractiveViewer` gives a fling, and the bars fade linearly.

import 'dart:math' as math;

import 'package:flutter/material.dart';

import '../metrics.dart';
import '../store/conversation.dart';
import '../store/when.dart';
import '../tokens.dart';
import 'blurhash.dart';
import 'glyph.dart';
import 'photo.dart' show megabytes;

/// The most a photo is decoded at, in pixels across: four screens' worth of
/// zoom on a phone, and what keeps a 100 MP photo out of memory.
const int photoViewerMaxDecode = 4096;

const double photoViewerMaxScale = 4;

/// What a double tap zooms to at least.
const double photoViewerDoubleTapScale = 3;

const _page = Color(0xFF08090A);

/// Opens [image] full screen, drawn from [picture], what the thread loaded.
Future<void> openPhotoViewer(
  BuildContext context, {
  required ImageAttachment image,
  required ImageProvider picture,
  required String sender,
  required String conversation,
  required DateTime at,
}) {
  return Navigator.of(context, rootNavigator: true).push(
    PageRouteBuilder<void>(
      opaque: true,
      barrierColor: _page,
      transitionDuration: const Duration(milliseconds: 160),
      reverseTransitionDuration: const Duration(milliseconds: 160),
      pageBuilder: (context, _, _) => PhotoViewer(image: image, picture: picture, sender: sender, conversation: conversation, at: at),
      transitionsBuilder: (context, animation, _, child) => MediaQuery.disableAnimationsOf(context)
          ? child
          : FadeTransition(
              opacity: CurvedAnimation(parent: animation, curve: Curves.linear),
              child: child,
            ),
    ),
  );
}

class PhotoViewer extends StatefulWidget {
  const PhotoViewer({
    super.key,
    required this.image,
    required this.picture,
    required this.sender,
    required this.conversation,
    required this.at,
  });

  final ImageAttachment image;
  final ImageProvider picture;
  final String sender;
  final String conversation;
  final DateTime at;

  @override
  State<PhotoViewer> createState() => _PhotoViewerState();
}

class _PhotoViewerState extends State<PhotoViewer> {
  final _zoom = TransformationController();
  var _bars = true;
  var _clamping = false;
  Offset _tapAt = Offset.zero;

  @override
  void initState() {
    super.initState();
    _zoom.addListener(_keepOnPhoto);
  }

  /// The photo as it sits unzoomed, in the viewer's own coordinates.
  Rect _photoRect(Size view) {
    final ratio = widget.image.width / widget.image.height;
    final size = ratio > view.aspectRatio ? Size(view.width, view.width / ratio) : Size(view.height * ratio, view.height);
    return Alignment.center.inscribe(size, Offset.zero & view);
  }

  /// A zoomed photo pans only as far as its own edges: the letterbox is not
  /// part of it, so it can never be dragged off the screen, and one smaller
  /// than the screen at that zoom stays centered. Runs on every change to the
  /// transform, a gesture's, a fling's and a double tap's alike.
  void _keepOnPhoto() {
    if (_clamping || !mounted) return;
    final view = context.size;
    if (view == null || view.isEmpty) return;
    final m = _zoom.value;
    final s = m.getMaxScaleOnAxis();
    final photo = _photoRect(view);
    double axis(double t, double lo, double hi, double room) {
      // lo, hi: the photo's edges unzoomed, room: the viewer's extent.
      final size = (hi - lo) * s;
      if (size <= room) return room / 2 - s * (lo + hi) / 2;
      return t.clamp(room - s * hi, -s * lo);
    }

    final t = m.getTranslation();
    final x = axis(t.x, photo.left, photo.right, view.width);
    final y = axis(t.y, photo.top, photo.bottom, view.height);
    if ((x - t.x).abs() < 0.01 && (y - t.y).abs() < 0.01) return;
    _clamping = true;
    _zoom.value = m.clone()..setTranslationRaw(x, y, 0);
    _clamping = false;
  }

  @override
  void dispose() {
    _zoom.removeListener(_keepOnPhoto);
    _zoom.dispose();
    super.dispose();
  }

  bool get _zoomed => _zoom.value.getMaxScaleOnAxis() > 1.001;

  void _toggleBars() => setState(() => _bars = !_bars);

  /// Out when zoomed; in, about the finger, when not. Set, not animated.
  void _doubleTap() {
    if (_zoomed) {
      _zoom.value = Matrix4.identity();
      return;
    }
    // Far enough that the photo covers the screen, as M-VIEW-02 draws it, and
    // never less than the floor.
    final view = context.size ?? Size.zero;
    final fitted = _photoRect(view).size;
    final cover = fitted.isEmpty ? 0.0 : math.max(view.width / fitted.width, view.height / fitted.height);
    final s = math.min(photoViewerMaxScale, math.max(photoViewerDoubleTapScale, cover));
    _zoom.value = Matrix4.diagonal3Values(s, s, 1)..setTranslationRaw(-(s - 1) * _tapAt.dx, -(s - 1) * _tapAt.dy, 0);
  }

  @override
  Widget build(BuildContext context) {
    // The page is black in either theme, so its words are the dark tokens'.
    const t = CatenaryTokens.dark;
    final fade = MediaQuery.disableAnimationsOf(context) ? Duration.zero : const Duration(milliseconds: 160);
    final image = widget.image;
    return Material(
      color: _page,
      child: Stack(
        fit: StackFit.expand,
        children: [
          GestureDetector(
            key: const ValueKey('viewer-photo'),
            behavior: HitTestBehavior.opaque,
            onTap: _toggleBars,
            onDoubleTapDown: (d) => _tapAt = d.localPosition,
            onDoubleTap: _doubleTap,
            child: InteractiveViewer(
              transformationController: _zoom,
              minScale: 1,
              maxScale: photoViewerMaxScale,
              child: Center(
                child: AspectRatio(aspectRatio: image.width / image.height, child: _photo(t)),
              ),
            ),
          ),
          Positioned(
            left: 0,
            right: 0,
            top: 0,
            child: _Bar(shown: _bars, fade: fade, child: _top(t)),
          ),
          Positioned(
            left: 0,
            right: 0,
            bottom: 0,
            child: _Bar(shown: _bars, fade: fade, child: _strip(t)),
          ),
        ],
      ),
    );
  }

  /// The photo, over its blurhash for the frames it takes to decode.
  Widget _photo(CatenaryTokens t) {
    final image = widget.image;
    final tooBig = image.width > photoViewerMaxDecode || image.height > photoViewerMaxDecode;
    return Stack(
      fit: StackFit.expand,
      children: [
        if (image.placeholder != null)
          BlurhashFill(hash: image.placeholder!, fallback: t.surfaceRaised)
        else
          ColoredBox(color: t.surfaceRaised),
        Semantics(
          image: true,
          label: image.filename,
          child: Image(
            // Capped on the long side, whatever the shape.
            image: tooBig
                ? ResizeImage(widget.picture, width: photoViewerMaxDecode, height: photoViewerMaxDecode, policy: ResizeImagePolicy.fit)
                : widget.picture,
            fit: BoxFit.contain,
            gaplessPlayback: true,
            // The thread's own decode worked; this one did not. The blurhash
            // stays, and nothing is forgotten about the picture.
            errorBuilder: (context, error, stack) => const SizedBox.shrink(),
          ),
        ),
      ],
    );
  }

  Widget _top(CatenaryTokens t) => SafeArea(
    bottom: false,
    child: SizedBox(
      height: 52,
      child: Row(
        children: [
          const SizedBox(width: 4),
          Semantics(
            button: true,
            label: 'Close photo',
            excludeSemantics: true,
            child: GestureDetector(
              key: const ValueKey('viewer-close'),
              behavior: HitTestBehavior.opaque,
              onTap: () => Navigator.of(context).maybePop(),
              child: SizedBox(
                width: 44,
                height: 44,
                child: Center(child: GlyphIcon(Glyph.cross, color: t.textPrimary, size: 15)),
              ),
            ),
          ),
          const SizedBox(width: 14),
          Expanded(
            child: Padding(
              padding: const EdgeInsets.only(right: 16),
              child: Column(
                mainAxisAlignment: MainAxisAlignment.center,
                crossAxisAlignment: CrossAxisAlignment.start,
                children: [
                  Text(
                    widget.sender,
                    key: const ValueKey('viewer-sender'),
                    maxLines: 1,
                    overflow: TextOverflow.ellipsis,
                    style: TextStyle(
                      fontFamily: fontSans,
                      fontSize: 14,
                      height: 19 / 14,
                      fontWeight: FontWeight.w600,
                      color: t.textPrimary,
                    ),
                  ),
                  Text(
                    '${widget.conversation.toUpperCase()} · ${clockTime(widget.at)}',
                    key: const ValueKey('viewer-where'),
                    maxLines: 1,
                    overflow: TextOverflow.ellipsis,
                    style: TextStyle(fontFamily: fontMono, fontSize: 9.5, height: 13 / 9.5, letterSpacing: 0.95, color: t.textSecondary),
                  ),
                ],
              ),
            ),
          ),
        ],
      ),
    ),
  );

  Widget _strip(CatenaryTokens t) {
    final image = widget.image;
    final style = TextStyle(
      fontFamily: fontMono,
      fontSize: 10.5,
      height: 14 / 10.5,
      color: t.textSecondary,
      fontFeatures: const [FontFeature.tabularFigures()],
    );
    return SafeArea(
      top: false,
      child: SizedBox(
        height: 48,
        child: Padding(
          padding: const EdgeInsets.symmetric(horizontal: 16),
          child: Row(
            children: [
              Expanded(
                child: Text(image.filename, key: const ValueKey('viewer-file'), maxLines: 1, overflow: TextOverflow.ellipsis, style: style),
              ),
              const SizedBox(width: 12),
              Text(
                '${image.width}×${image.height}${image.bytes != null ? ' · ${megabytes(image.bytes!)}' : ''}',
                key: const ValueKey('viewer-size'),
                style: style,
              ),
            ],
          ),
        ),
      ),
    );
  }
}

/// A bar that fades with the others, and takes no tap while it is gone.
class _Bar extends StatelessWidget {
  const _Bar({required this.shown, required this.fade, required this.child});

  final bool shown;
  final Duration fade;
  final Widget child;

  @override
  Widget build(BuildContext context) => IgnorePointer(
    ignoring: !shown,
    child: AnimatedOpacity(opacity: shown ? 1 : 0, duration: fade, curve: Curves.linear, child: child),
  );
}
