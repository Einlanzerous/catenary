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
// The photo comes from [PictureBuilder] like the thread's own: a photo the
// device holds is read from the cache and no request is made. It is decoded at
// its own size, capped, and not at the thread's cover size.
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
import 'picture.dart';

/// The most a photo is decoded at, in pixels across: four screens' worth of
/// zoom on a phone, and what keeps a 100 MP photo out of memory.
const int photoViewerMaxDecode = 4096;

const double photoViewerMaxScale = 4;

/// What a double tap zooms to at least.
const double photoViewerDoubleTapScale = 3;

const _page = Color(0xFF08090A);

/// Opens [image] full screen. The route is pushed on the root navigator, which
/// is above the thread's [Pictures], so the source is carried across.
Future<void> openPhotoViewer(
  BuildContext context, {
  required ImageAttachment image,
  required String sender,
  required String conversation,
  required DateTime at,
}) {
  final source = Pictures.maybeOf(context);
  return Navigator.of(context, rootNavigator: true).push(
    PageRouteBuilder<void>(
      opaque: true,
      barrierColor: _page,
      transitionDuration: const Duration(milliseconds: 160),
      reverseTransitionDuration: const Duration(milliseconds: 160),
      pageBuilder: (context, _, _) {
        final viewer = PhotoViewer(image: image, sender: sender, conversation: conversation, at: at);
        return source == null ? viewer : Pictures(source: source, child: viewer);
      },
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
  const PhotoViewer({super.key, required this.image, required this.sender, required this.conversation, required this.at});

  final ImageAttachment image;
  final String sender;
  final String conversation;
  final DateTime at;

  @override
  State<PhotoViewer> createState() => _PhotoViewerState();
}

class _PhotoViewerState extends State<PhotoViewer> {
  final _zoom = TransformationController();
  var _bars = true;
  Offset _tapAt = Offset.zero;

  @override
  void dispose() {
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
    final ratio = widget.image.width / widget.image.height;
    final fitted = ratio > view.aspectRatio ? Size(view.width, view.width / ratio) : Size(view.height * ratio, view.height);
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
                child: AspectRatio(
                  aspectRatio: image.width / image.height,
                  child: PictureBuilder(url: image.url, builder: (context, picture) => _photo(context, t, picture)),
                ),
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

  Widget _photo(BuildContext context, CatenaryTokens t, PictureState picture) {
    final image = widget.image;
    final fetched = picture.image;
    return Stack(
      fit: StackFit.expand,
      children: [
        if (image.placeholder != null)
          BlurhashFill(hash: image.placeholder!, fallback: t.surfaceRaised)
        else
          ColoredBox(color: t.surfaceRaised),
        if (fetched != null)
          Semantics(
            image: true,
            label: image.filename,
            child: Image(
              image: image.width <= photoViewerMaxDecode ? fetched : ResizeImage(fetched, width: photoViewerMaxDecode),
              fit: BoxFit.contain,
              gaplessPlayback: true,
              errorBuilder: (context, error, stack) {
                picture.broken();
                return const SizedBox.shrink();
              },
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
