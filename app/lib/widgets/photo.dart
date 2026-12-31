// A photo in a message (CANT-467), built to the mobile canvas: `Catenary
// Mobile.dc.html`, section 04 · C.
//
//   box      edge to edge within the 16px padding, the photo's own ratio,
//            capped at 320 tall (M10): a portrait photo should not eat a whole
//            screen of scroll. It is the same height in every state (M14),
//            from the stored dimensions, so nothing moves when bytes arrive.
//   loading  the blurhash, and `LOADING · 41%` over it while bytes come down
//   loaded   the photo, covering the box
//   footer   filename, pixel size, and the byte size once loaded
//
// M-IMG-01 (CANT-476), in the same box:
//   offline  the blurhash, `OFFLINE` bottom left, and no button (M16): it loads
//            by itself when the network returns
//   failed   the blurhash, `COULDN'T LOAD` bottom left and a 44px RETRY centered,
//            for a photo that failed with the device online
// A loaded photo opens full screen on a tap (`photo_viewer.dart`, CANT-477).
// Neither is red (M15): `signal.fault` is a message that failed to send.

import 'package:flutter/material.dart';

import '../metrics.dart';
import '../store/conversation.dart';
import '../tokens.dart';
import 'blurhash.dart';
import 'picture.dart';
import 'pulse.dart';

/// The most of a thread's height a photo takes (M10).
const double photoMaxHeight = 320;

/// The canvas's `2.1 MB`, as the web client writes it.
String megabytes(int bytes) => '${(bytes / (1024 * 1024)).toStringAsFixed(1)} MB';

class ImageBlock extends StatelessWidget {
  const ImageBlock({super.key, required this.image, this.onOpen});

  final ImageAttachment image;

  /// A tap on a LOADED photo (CANT-477). A photo that has not arrived opens
  /// nothing: there is nothing to see larger.
  final void Function(ImageProvider picture)? onOpen;

  @override
  Widget build(BuildContext context) {
    final t = CatenaryTokens.of(context);
    final footer = TextStyle(fontFamily: fontMono, fontSize: 9, height: 12 / 9, color: t.textMeta, fontFeatures: const [FontFeature.tabularFigures()]);
    return PictureBuilder(
      url: image.url,
      builder: (context, picture) => _opens(picture, Container(
        decoration: BoxDecoration(
          color: t.surfaceLift,
          border: Border.all(color: t.lineEdge),
        ),
        child: Column(
          crossAxisAlignment: CrossAxisAlignment.stretch,
          children: [
            ConstrainedBox(
              constraints: const BoxConstraints(maxHeight: photoMaxHeight),
              child: AspectRatio(
                key: const ValueKey('photo-box'),
                aspectRatio: image.width / image.height,
                child: ClipRect(
                  child: LayoutBuilder(builder: (context, box) => _plane(context, t, box.biggest, picture)),
                ),
              ),
            ),
            Container(
              decoration: BoxDecoration(
                border: Border(top: BorderSide(color: t.lineInner)),
              ),
              padding: const EdgeInsets.symmetric(horizontal: 8, vertical: 5),
              child: Row(
                children: [
                  Expanded(child: Text(image.filename, maxLines: 1, overflow: TextOverflow.ellipsis, style: footer)),
                  const SizedBox(width: 12),
                  Text(
                    '${image.width}×${image.height}${picture.image != null && image.bytes != null ? ' · ${megabytes(image.bytes!)}' : ''}',
                    key: const ValueKey('photo-size'),
                    style: footer,
                  ),
                ],
              ),
            ),
          ],
        ),
      )),
    );
  }

  Widget _opens(PictureState picture, Widget block) {
    final open = onOpen;
    if (open == null || picture.image == null) return block;
    return Semantics(
      button: true,
      label: 'Open photo ${image.filename}',
      excludeSemantics: true,
      child: GestureDetector(key: const ValueKey('photo-open'), behavior: HitTestBehavior.opaque, onTap: () => open(picture.image!), child: block),
    );
  }

  Widget _plane(BuildContext context, CatenaryTokens t, Size box, PictureState picture) {
    final fetched = picture.image;
    final download = picture.download;
    return Stack(
      fit: StackFit.expand,
      children: [
        // With no photo to name, the canvas's own placeholder fill; a photo
        // the server sent no hash for is a flat plane until it arrives.
        if (image.url == null)
          CustomPaint(
            painter: _HatchPainter(t.surfaceRaised, t.surfaceLift),
            child: Center(
              child: Text('PHOTO', style: TextStyle(fontFamily: fontMono, fontSize: 10, letterSpacing: 1.2, color: t.textPlaceholder)),
            ),
          )
        else if (image.placeholder != null)
          BlurhashFill(hash: image.placeholder!, fallback: t.surfaceRaised)
        else
          ColoredBox(color: t.surfaceRaised),
        if (fetched != null)
          Image(
            image: coverSized(fetched, box: box, width: image.width, height: image.height, devicePixelRatio: MediaQuery.devicePixelRatioOf(context)),
            fit: BoxFit.cover,
            gaplessPlayback: true,
            semanticLabel: image.filename,
            frameBuilder: (context, child, frame, sync) => AnimatedOpacity(
              opacity: frame == null ? 0 : 1,
              duration: const Duration(milliseconds: 160),
              curve: Curves.linear,
              child: child,
            ),
            errorBuilder: (context, error, stack) {
              picture.broken();
              return const SizedBox.shrink();
            },
          ),
        if (download != null) Positioned(left: 10, bottom: 10, child: _loading(context, t, download)),
        if (download == null && fetched == null && picture.failure != null) ...[
          Positioned(left: 10, bottom: 10, child: _tag(t, picture.failure == PictureFailure.offline ? 'OFFLINE' : 'COULDN\u2019T LOAD')),
          if (picture.failure == PictureFailure.failed) Center(child: _retry(t, picture.retry)),
        ],
      ],
    );
  }

  Widget _tag(CatenaryTokens t, String text) => Container(
        color: t.surfaceBase.withValues(alpha: 0.82),
        padding: const EdgeInsets.symmetric(horizontal: 6, vertical: 3),
        child: Text(
          text,
          key: const ValueKey('photo-failure'),
          style: TextStyle(fontFamily: fontMono, fontSize: 9, height: 12 / 9, letterSpacing: 1.08, color: t.textPrimary),
        ),
      );

  Widget _retry(CatenaryTokens t, VoidCallback onPressed) => Semantics(
        button: true,
        label: 'Retry loading ${image.filename}',
        excludeSemantics: true,
        child: GestureDetector(
          key: const ValueKey('photo-retry'),
          behavior: HitTestBehavior.opaque,
          onTap: onPressed,
          child: Container(
            height: 44,
            padding: const EdgeInsets.symmetric(horizontal: 18),
            decoration: BoxDecoration(color: t.surfaceBase.withValues(alpha: 0.82), border: Border.all(color: t.textSecondary)),
            child: Center(
              widthFactor: 1,
              child: Text('RETRY', style: TextStyle(fontFamily: fontMono, fontSize: 10.5, height: 1, letterSpacing: 1.47, color: t.textPrimary)),
            ),
          ),
        ),
      );

  Widget _loading(BuildContext context, CatenaryTokens t, PictureDownload download) {
    // The length the server declared, or the one the message carries.
    final total = download.total ?? image.bytes ?? 0;
    final percent = total <= 0 ? 0 : (download.received * 100 ~/ total).clamp(0, 100);
    final dot = SizedBox(width: 5, height: 5, child: ColoredBox(color: t.accentWire));
    return Row(
      mainAxisSize: MainAxisSize.min,
      children: [
        if (MediaQuery.disableAnimationsOf(context)) dot else Pulse(period: const Duration(milliseconds: 1200), child: dot),
        const SizedBox(width: 7),
        Container(
          color: t.surfaceBase.withValues(alpha: 0.7),
          padding: const EdgeInsets.symmetric(horizontal: 6, vertical: 3),
          child: Text(
            'LOADING · $percent%',
            key: const ValueKey('photo-loading'),
            style: TextStyle(fontFamily: fontMono, fontSize: 9, height: 12 / 9, letterSpacing: 1.08, color: t.textPrimary, fontFeatures: const [FontFeature.tabularFigures()]),
          ),
        ),
      ],
    );
  }
}

/// 8px diagonal bands in two surface tokens: the canvas's placeholder fill.
class _HatchPainter extends CustomPainter {
  const _HatchPainter(this.a, this.b);

  final Color a;
  final Color b;

  @override
  void paint(Canvas canvas, Size size) {
    canvas.drawRect(Offset.zero & size, Paint()..color = b);
    final band = Paint()
      ..color = a
      ..strokeWidth = 8 * 0.7071
      ..style = PaintingStyle.stroke;
    const step = 16.0 * 1.4142;
    for (var x = -size.height; x < size.width + size.height; x += step) {
      canvas.drawLine(Offset(x, size.height), Offset(x + size.height, 0), band);
    }
  }

  @override
  bool shouldRepaint(_HatchPainter old) => old.a != a || old.b != b;
}
