// The thread — canvas frame 02, `Catenary Mobile.dc.html`.
//
// NO BUBBLES. A message is a line of a document: an author's run opens with
// a header — an 18px tile, the name, the time — and continuation lines drop
// it (narrow call M1: with no room for the desktop's 72px gutter, the time
// moves inline and appears on group headers only). Your own messages are a
// one-step surface lift and an accent "You", so a long thread reads as a
// document and not as a chat.
//
// Body text stays 15px (M3): density comes from 16px horizontal padding and a
// 24px line, never from smaller type. Status is a mark at the right of your
// own group's header (M2).
//
// THE HEADER READS `7 MEMBERS · TLS`, NOT E2E. The server can read these
// messages, and a badge asserting otherwise is the one claim this surface
// must not make. Over an `http` address its last word is CLEARTEXT.

import 'dart:async';
import 'dart:math' as math;

import 'package:flutter/material.dart';
import 'package:flutter/rendering.dart';

import 'metrics.dart';
import 'store/attach.dart';
import 'widgets/attach_zone.dart';
import 'store/connection.dart';
import 'store/conversation.dart';
import 'store/link.dart';
import 'store/status.dart';
import 'store/voice.dart';
import 'store/when.dart';
import 'tokens.dart';
import 'widgets/composer.dart';
import 'widgets/connection_banner.dart';
import 'widgets/glyph.dart';
import 'widgets/held_chip.dart';
import 'widgets/link_card.dart';
import 'widgets/pulse.dart';
import 'widgets/status_mark.dart';
import 'widgets/typing_row.dart';
import 'widgets/waveform.dart';

// The header's three controls. The canvas draws ‹ at 13px and ⌕ ⋯ at 11px with
// no tap target; the app deliberately runs the glyphs about 50% larger and
// gives each a 48dp target (CANT-300).
const double _headerTarget = 48;
const double _headerBackGlyph = 20;
const double _headerGlyph = 17;

class ThreadScreen extends StatelessWidget {
  const ThreadScreen({
    super.key,
    required this.conversation,
    required this.connection,
    this.onBack,
    this.onRetry,
    this.onReenroll,
    this.onSend,
    this.onRetryMessage,
    this.onDiscardMessage,
    this.onPickImage,
    this.onPasteImages,
    this.onDiscardPicked,
    this.onSendPicked,
    this.onStartRecording,
    this.onCancelRecording,
    this.onSendRecording,
    this.onPreviewLink,
    this.onSendLinked,
    this.onSendPickedLinked,
    this.onOpenLink,
    this.onShown,
    this.onVisible,
  });

  /// Whether this thread's route is the current one.
  final void Function(bool shown)? onShown;

  /// The ids of the messages whose bottom edge is in the thread's viewport,
  /// after every layout and scroll.
  final void Function(Set<String> messageIds)? onVisible;

  final ConversationView conversation;
  final ConnectionView connection;
  final VoidCallback? onBack;

  /// The banner's two actions, passed through to it.
  final VoidCallback? onRetry;
  final VoidCallback? onReenroll;

  /// The composer's send, given the draft. The draft is cleared once this
  /// completes and kept when it throws.
  final Future<void> Function(String text)? onSend;

  /// ADD: opens the picker. NULL DIMS ADD, and nothing else does: the caller
  /// passes it only when the outbox says a picked file would be accepted.
  final Future<PickOutcome?> Function()? onPickImage;

  /// Paste: images the keyboard inserted into the field, through the store's
  /// one gate (CANT-356). Passed with [onPickImage], under the same predicate.
  final Future<PickOutcome> Function(List<PastedImage> images)? onPasteImages;
  final void Function(PickedImage image)? onDiscardPicked;

  /// The composer's send with its one held image, given the draft.
  final Future<void> Function(String text, PickedImage image)? onSendPicked;

  /// REC and the recording's two ways out. A NULL [onStartRecording] DRAWS REC
  /// DISABLED: the caller passes it only while the voice gate is on
  /// (store/voice.dart). The other two matter only once a recording has started,
  /// which a null start prevents.
  final Future<RecordStart> Function()? onStartRecording;
  final Future<void> Function()? onCancelRecording;
  final Future<void> Function()? onSendRecording;

  /// The server's preview of a URL being composed (`POST /link-previews`), or
  /// null when it has none. BOTH of these two or NEITHER: a chip that
  /// promised a card must be able to send one, so the composer draws no chip
  /// unless [onSendLinked] can bind it (the client never claims what it
  /// cannot keep).
  final Future<LinkPreviewView?> Function(String url)? onPreviewLink;

  /// The composer's send with a settled preview, given the draft.
  final Future<void> Function(String text, LinkPreviewView preview)? onSendLinked;

  /// The send with a held image AND a settled preview: both attachments. When
  /// null, the link chip is not drawn while an image is held, so the chip never
  /// promises a card the send will not carry.
  final Future<void> Function(String text, PickedImage image, LinkPreviewView preview)? onSendPickedLinked;

  /// Opens a card's URL in the system browser.
  final void Function(String url)? onOpenLink;

  /// RETRY and DELETE on a failed message, given its `client_id` (the
  /// message's `id`).
  final Future<void> Function(String clientId)? onRetryMessage;
  final Future<void> Function(String clientId)? onDiscardMessage;

  @override
  Widget build(BuildContext context) {
    final t = CatenaryTokens.of(context);
    final c = conversation;
    final mono = TextStyle(fontFamily: fontMono, color: t.textMeta);
    return Scaffold(
      backgroundColor: t.surfaceBase,
      body: SafeArea(
        child: Column(
          crossAxisAlignment: CrossAxisAlignment.stretch,
          children: [
            Container(
              // 48 of row under a 1px hairline: the controls' 48dp targets fit.
              height: 49,
              decoration: BoxDecoration(
                color: t.surfaceRail,
                border: Border(bottom: BorderSide(color: t.lineHair)),
              ),
              child: Row(
                children: [
                  // 48dp, Android's tap-target floor (CANT-300): the back
                  // affordance is the pane's only way out.
                  GestureDetector(
                    key: const ValueKey('thread-back'),
                    behavior: HitTestBehavior.opaque,
                    onTap: onBack ?? () => Navigator.of(context).maybePop(),
                    child: SizedBox(
                      width: _headerTarget,
                      height: _headerTarget,
                      child: Center(
                        child: Text('‹', style: mono.copyWith(fontSize: _headerBackGlyph, color: t.accentWire)),
                      ),
                    ),
                  ),
                  Expanded(
                    child: Column(
                      mainAxisAlignment: MainAxisAlignment.center,
                      crossAxisAlignment: CrossAxisAlignment.start,
                      children: [
                        Text(
                          c.name,
                          maxLines: 1,
                          overflow: TextOverflow.ellipsis,
                          style: TextStyle(
                            fontFamily: fontSans,
                            fontSize: 14.5,
                            height: 19 / 14.5,
                            fontWeight: FontWeight.w600,
                            color: t.textPrimary,
                          ),
                        ),
                        Text(
                          c.subtitle,
                          key: const ValueKey('thread-subtitle'),
                          style: mono.copyWith(fontSize: 9.5, height: 13 / 9.5, letterSpacing: 0.95),
                        ),
                      ],
                    ),
                  ),
                  // Drawn disabled: search and the thread's menu are not built.
                  SizedBox(
                    key: const ValueKey('thread-search'),
                    width: _headerTarget,
                    height: _headerTarget,
                    child: Center(child: GlyphIcon(Glyph.search, color: t.textDisabled, size: _headerGlyph)),
                  ),
                  SizedBox(
                    key: const ValueKey('thread-more'),
                    width: _headerTarget,
                    height: _headerTarget,
                    child: Center(child: GlyphIcon(Glyph.more, color: t.textDisabled, size: _headerGlyph)),
                  ),
                ],
              ),
            ),
            ConnectionBanner(connection: connection, onRetry: onRetry, onReenroll: onReenroll),
            Expanded(
              child: _ThreadLog(
                conversation: c,
                onShown: onShown,
                onVisible: onVisible,
                onRetryMessage: onRetryMessage,
                onDiscardMessage: onDiscardMessage,
                onOpenLink: onOpenLink,
              ),
            ),
            if (onSend == null)
              Composer(connection: connection)
            else
              _ThreadComposer(
                connection: connection,
                onSend: onSend!,
                onPickImage: onPickImage,
                onPasteImages: onPasteImages,
                onDiscardPicked: onDiscardPicked,
                onSendPicked: onSendPicked,
                onStartRecording: onStartRecording,
                onCancelRecording: onCancelRecording,
                onSendRecording: onSendRecording,
                onPreviewLink: onPreviewLink,
                onSendLinked: onSendLinked,
                onSendPickedLinked: onSendPickedLinked,
              ),
          ],
        ),
      ),
    );
  }
}

/// How close to the bottom still counts as at it (the web client's 4px).
const double _atBottom = 4;

/// A box that keeps its height, for a row of the list or one message of a
/// row. A viewport may read it while laying out, where it may not ask a
/// grandchild its size. [messageId] is null for a row.
class _Measured extends SingleChildRenderObjectWidget {
  const _Measured({this.messageId, this.anchor, required Widget super.child});

  final String? messageId;

  /// What the message keeps through its ack: `client_id` where it has one.
  final String? anchor;

  @override
  _RenderMeasured createRenderObject(BuildContext context) => _RenderMeasured()
    ..messageId = messageId
    ..anchor = anchor;

  @override
  void updateRenderObject(BuildContext context, _RenderMeasured renderObject) => renderObject
    ..messageId = messageId
    ..anchor = anchor;
}

class _RenderMeasured extends RenderProxyBox {
  String? messageId;
  String? anchor;
  var height = 0.0;

  @override
  void performLayout() {
    super.performLayout();
    height = size.height;
  }
}

/// Every message laid out under [o], with how far below [o]'s top its lower
/// edge is.
void _messagesUnder(RenderObject o, double dy, void Function(_RenderMeasured message, double bottom) found) {
  o.visitChildren((child) {
    final data = child.parentData;
    final top = dy + (data is BoxParentData ? data.offset.dy : 0);
    if (child is _RenderMeasured && child.messageId != null) {
      found(child, top + child.height);
    } else {
      _messagesUnder(child, top, found);
    }
  });
}

/// A message the list has laid out: where its lower and upper edges stand,
/// measured up from the bottom of the log. The first of a run reaches up to
/// the run's header.
typedef _Laid = ({String id, String anchor, double bottom, double top});

// Only your own `client_id`s: two senders' could collide, and a key may not.
String _keyOf(ThreadMessage m) => m.mine ? m.clientId ?? m.id : m.id;

/// The thread's messages. THE LIST HOLDS ITS PLACE: at the bottom it follows
/// whatever arrives, and so it does for a message of your own; scrolled up,
/// what is on screen stays where it is. It reports whether its route is shown
/// and which messages are on screen, for the read marks, and floats "↓ N NEW"
/// while something of somebody else's is below the screen (M-NEW-01). The pill
/// is a view of the scroll position alone and has no part in any mark.
class _ThreadLog extends StatefulWidget {
  const _ThreadLog({
    required this.conversation,
    this.onShown,
    this.onVisible,
    this.onRetryMessage,
    this.onDiscardMessage,
    this.onOpenLink,
  });

  final ConversationView conversation;
  final void Function(bool shown)? onShown;
  final void Function(Set<String> messageIds)? onVisible;
  final Future<void> Function(String clientId)? onRetryMessage;
  final Future<void> Function(String clientId)? onDiscardMessage;
  final void Function(String url)? onOpenLink;

  @override
  State<_ThreadLog> createState() => _ThreadLogState();
}

class _ThreadLogState extends State<_ThreadLog> {
  late final _HoldingController _scroll = _HoldingController(this);
  final _list = GlobalKey();
  var _shown = true;
  var _reporting = false;

  /// Go to the bottom at the next layout.
  var _follow = false;

  /// The newest server seq this visit has had on screen, or passed above it.
  /// The thread opens at the bottom, so everything held by then.
  late int _reached = _newest(widget.conversation);

  /// The messages of other people past [_reached]: how many, and the first.
  final _below = ValueNotifier<({int count, String first})?>(null);

  /// The message the pill is taking the reader to, until it is laid out.
  String? _goTo;

  /// Where messages' lower edges stood at the last layout, measured up from
  /// the bottom of the log, the best to hold first.
  List<(String, double)> _anchors = const [];

  /// This frame's layout is the first over newer messages. Only then may what
  /// was on screen be looked for further back: a scroll that leaves it behind
  /// is the reader's own.
  var _grew = false;

  /// How far this layout has gone looking for them.
  var _stepped = 0.0;

  @override
  void initState() {
    super.initState();
    _scroll.addListener(_report);
    _report();
  }

  @override
  void didChangeDependencies() {
    super.didChangeDependencies();
    final shown = ModalRoute.isCurrentOf(context) ?? true;
    if (shown != _shown) {
      _shown = shown;
      _report();
    }
  }

  @override
  void didUpdateWidget(_ThreadLog old) {
    super.didUpdateWidget(old);
    if (old.conversation.id != widget.conversation.id) {
      _reached = _newest(widget.conversation);
      _below.value = null;
      _goTo = null;
    }
    final before = old.conversation.messages;
    final after = widget.conversation.messages;
    final held = {for (final m in before) _keyOf(m)};
    final newest = _newest(old.conversation);
    // Your own send, not your older messages arriving from a sync.
    final sent = after.any((m) => m.mine && m.seq > newest && !held.contains(_keyOf(m)));
    final position = _scroll.hasClients ? _scroll.position : null;
    if (position != null && (sent || position.pixels <= _atBottom)) {
      _follow = true;
      // For this frame's layout and no later one.
      WidgetsBinding.instance.addPostFrameCallback((_) => _follow = false);
    }
    if (_newest(widget.conversation) > newest) {
      _grew = true;
      WidgetsBinding.instance.addPostFrameCallback((_) => _grew = false);
    }
    _report();
  }

  @override
  void dispose() {
    _below.dispose();
    _scroll.dispose();
    super.dispose();
  }

  /// After this frame: whether the route is shown, and what is on screen.
  void _report() {
    if (_reporting) return;
    _reporting = true;
    WidgetsBinding.instance.addPostFrameCallback((_) {
      _reporting = false;
      if (!mounted) return;
      widget.onShown?.call(_shown);
      final at = _onScreen();
      if (at != null) {
        widget.onVisible?.call(at.seen);
        _countBelow(at.passed);
      }
    });
    WidgetsBinding.instance.ensureVisualUpdate();
  }

  /// Of the messages laid out: those whose bottom edge is in the viewport,
  /// and those whose bottom edge is in it or above it.
  ({Set<String> seen, Set<String> passed})? _onScreen() {
    final box = _list.currentContext?.findRenderObject();
    if (box is! RenderBox || !box.hasSize) return null;
    final seen = <String>{};
    final passed = <String>{};
    void visit(RenderObject o) {
      if (o is _RenderMeasured && o.messageId != null && o.hasSize) {
        final bottom = o.localToGlobal(Offset(0, o.size.height), ancestor: box).dy;
        // A pixel of grace for fractional layout.
        if (bottom <= box.size.height + 1) {
          passed.add(o.messageId!);
          if (bottom > 0) seen.add(o.messageId!);
        }
        return;
      }
      o.visitChildren(visit);
    }

    box.visitChildren(visit);
    return (seen: seen, passed: passed);
  }

  static Iterable<ThreadMessage> _log(ConversationView c) => c.messages.take(c.messages.length - c.unacked);

  static int _newest(ConversationView c) => _log(c).fold(0, (n, m) => math.max(n, m.seq));

  /// Taken after a layout, so an arrival that is about to be followed never
  /// draws the pill for a frame.
  void _countBelow(Set<String> passed) {
    for (final m in _log(widget.conversation)) {
      if (m.seq > _reached && passed.contains(m.id)) _reached = m.seq;
    }
    var count = 0;
    String? first;
    for (final m in _log(widget.conversation)) {
      if (m.mine || m.seq <= _reached) continue;
      count++;
      first ??= m.id;
    }
    _below.value = first == null ? null : (count: count, first: first);
  }

  /// The first message not yet reached, at the top of the screen, with no
  /// motion.
  void _goToFirstNew(String id) {
    if (!_scroll.hasClients) return;
    final position = _scroll.position;
    _goTo = id;
    _anchors = const [];
    final step = _toTarget(_laidOut(), position.pixels, position.viewportDimension);
    if (step == 0) {
      _goTo = null;
    } else {
      position.jumpTo(position.pixels + step);
    }
  }

  /// How far to move for [_goTo] to start at the top of the screen. The list
  /// lays out only what is near, so a far one is approached a screen at a
  /// time, each step inside the same frame's layout.
  double _toTarget(List<_Laid> laid, double pixels, double viewport) {
    for (final m in laid) {
      if (m.id != _goTo) continue;
      _goTo = null;
      return math.max(0.0, m.top - viewport) - pixels;
    }
    return math.max(0.0, pixels - viewport) - pixels;
  }

  /// The messages the list has laid out, newest first.
  List<_Laid> _laidOut() {
    RenderSliverMultiBoxAdaptor? sliver;
    void find(RenderObject o) {
      if (o is RenderSliverMultiBoxAdaptor) {
        sliver = o;
      } else if (sliver == null) {
        o.visitChildren(find);
      }
    }

    _list.currentContext?.findRenderObject()?.visitChildren(find);
    final found = <_Laid>[];
    for (var child = sliver?.firstChild; child != null; child = sliver!.childAfter(child)) {
      final offset = (child.parentData! as SliverMultiBoxAdaptorParentData).layoutOffset;
      _RenderMeasured? row;
      void findRow(RenderObject o) {
        if (o is _RenderMeasured) {
          row = o;
        } else if (row == null) {
          o.visitChildren(findRow);
        }
      }

      findRow(child);
      if (row == null || offset == null) continue;
      final run = <_Laid>[];
      // The list is reversed: a row's offset is its lower edge.
      final top = offset + row!.height;
      _messagesUnder(row!, 0, (m, bottom) {
        run.add((
          id: m.messageId!,
          anchor: m.anchor!,
          bottom: top - bottom,
          top: run.isEmpty ? top : top - bottom + m.height,
        ));
      });
      found.addAll(run.reversed);
    }
    return found;
  }

  /// Called after each layout of the list: how far the position must move for
  /// what is on screen to stay where it was.
  double _correction(double pixels, double viewport, double max) {
    _report();
    if (_follow) {
      _anchors = const [];
      if (pixels != 0) return -pixels;
    }
    final laid = _laidOut();
    if (_goTo != null) {
      final step = _toTarget(laid, pixels, viewport);
      if (step.abs() > 0.5) return step;
      _goTo = null;
    }
    final ends = [for (final m in laid) (m.anchor, m.bottom)];
    // A pass with nothing to measure says nothing about where things stood.
    if (ends.isEmpty) return 0;
    if (pixels > _atBottom) {
      final now = Map.fromEntries([for (final (key, at) in ends) MapEntry(key, at)]);
      var near = false;
      for (final (key, was) in _anchors) {
        final at = now[key];
        if (at == null) continue;
        near = true;
        // Less what was already moved to bring it into reach.
        final shift = at - was - _stepped;
        _stepped = 0;
        if (shift.abs() > 0.5) {
          _anchors = [(key, at)];
          return shift;
        }
        break;
      }
      // So much arrived at once that nothing that was here is still laid out:
      // look a screen further back, within this same layout.
      if (!near && _grew && _anchors.isNotEmpty) {
        final held = {for (final m in widget.conversation.messages) _keyOf(m)};
        final step = math.min(viewport, max - pixels);
        if (step > 0.5 && _anchors.any((a) => held.contains(a.$1))) {
          _stepped += step;
          return step;
        }
      }
    }
    _stepped = 0;
    // The topmost of those on screen is held first: nothing that arrives below
    // moves what is between it and the reader.
    final top = pixels + viewport;
    _anchors = [
      ...ends.where((e) => e.$2 <= top).toList().reversed,
      ...ends.where((e) => e.$2 > top),
    ];
    return 0;
  }

  @override
  Widget build(BuildContext context) {
    final t = CatenaryTokens.of(context);
    final c = widget.conversation;
    final rows = threadRows(c);
    final keys = <String>[];
    for (var i = 0; i < rows.length; i++) {
      keys.add(switch (rows[i]) {
        // A date is followed by the run it dates.
        DayRow() => 'day-${_keyOf((rows[rows[i + 1] is NewRow ? i + 2 : i + 1] as GroupRow).first)}',
        NewRow() => 'new',
        GroupRow(:final first) => 'run-${_keyOf(first)}',
      });
    }
    // The typing indicator is the thread's own last row (10a), and the list's
    // first: it grows from the bottom.
    final newestFirst = ['typing', ...keys.reversed];
    final at = {for (var i = 0; i < newestFirst.length; i++) newestFirst[i]: i};

    Widget row(ThreadRow row) => switch (row) {
          DayRow(:final day) => _Rule(label: dayLabel(day), color: t.textMeta, line: t.lineHair, top: 4, bottom: 12),
          NewRow(:final count) => _Rule(
              key: const ValueKey('thread-new'),
              label: '$count NEW',
              color: t.accentWire,
              line: t.accentRule,
              top: 14,
              bottom: 10,
            ),
          GroupRow() => MessageGroup(
              group: row,
              memberCount: c.memberCount,
              onRetry: widget.onRetryMessage,
              onDiscard: widget.onDiscardMessage,
              onOpenLink: widget.onOpenLink,
            ),
        };

    // The newest message is what a thread is opened for, so the list grows
    // from the bottom; a thread shorter than the screen still starts at the
    // top, under its header.
    final list = Align(
      alignment: Alignment.topCenter,
      child: ListView.builder(
        key: _list,
        controller: _scroll,
        reverse: true,
        shrinkWrap: true,
        padding: const EdgeInsets.only(top: 10),
        itemCount: newestFirst.length,
        findChildIndexCallback: (key) => at[(key as ValueKey<String>).value],
        itemBuilder: (_, i) {
          final key = newestFirst[i];
          return KeyedSubtree(
            key: ValueKey(key),
            child: _Measured(
              child: i == 0 ? TypingRow(names: c.typing) : row(rows[rows.length - i]),
            ),
          );
        },
      ),
    );

    // The pill lies over the list, so nothing moves when it comes or goes.
    return Stack(
      fit: StackFit.expand,
      children: [
        list,
        ValueListenableBuilder(
          valueListenable: _below,
          builder: (_, below, _) => below == null
              ? const SizedBox.shrink()
              : Align(
                  alignment: Alignment.bottomCenter,
                  child: Padding(
                    padding: const EdgeInsets.only(bottom: 12),
                    child: _NewPill(count: below.count, onTap: () => _goToFirstNew(below.first)),
                  ),
                ),
        ),
      ],
    );
  }
}

/// M-NEW-01's "↓ 3 NEW": 44 tall, above the composer.
class _NewPill extends StatelessWidget {
  const _NewPill({required this.count, required this.onTap});

  final int count;
  final VoidCallback onTap;

  @override
  Widget build(BuildContext context) {
    final t = CatenaryTokens.of(context);
    return Semantics(
      key: const ValueKey('thread-new-pill'),
      container: true,
      button: true,
      label: '$count new ${count == 1 ? 'message' : 'messages'} below, go to the first',
      child: Material(
        color: t.accentWire,
        child: InkWell(
          // No ripple: nothing in the thread moves for this.
          splashFactory: NoSplash.splashFactory,
          onTap: onTap,
          child: Container(
            height: 44,
            padding: const EdgeInsets.symmetric(horizontal: 16),
            child: Center(
              widthFactor: 1,
              child: ExcludeSemantics(
                child: Text(
                  '↓ $count NEW',
                  style: TextStyle(
                    fontFamily: fontMono,
                    fontSize: 10,
                    fontWeight: FontWeight.w500,
                    letterSpacing: 1,
                    color: t.onAccent,
                    fontFeatures: const [FontFeature.tabularFigures()],
                  ),
                ),
              ),
            ),
          ),
        ),
      ),
    );
  }
}

class _HoldingController extends ScrollController {
  _HoldingController(this.log);

  final _ThreadLogState log;

  @override
  ScrollPosition createScrollPosition(ScrollPhysics physics, ScrollContext context, ScrollPosition? oldPosition) =>
      _HoldingPosition(log, physics: physics, context: context, oldPosition: oldPosition);
}

/// A position that is corrected within the layout that moved the content, so
/// no frame shows it elsewhere.
class _HoldingPosition extends ScrollPositionWithSingleContext {
  _HoldingPosition(this.log, {required super.physics, required super.context, super.oldPosition});

  final _ThreadLogState log;

  @override
  void correctBy(double correction) {
    // The list's own correction moves the rows it has laid out with it.
    log._anchors = [for (final (key, offset) in log._anchors) (key, offset + correction)];
    super.correctBy(correction);
  }

  @override
  bool applyContentDimensions(double minScrollExtent, double maxScrollExtent) {
    final correction = log._correction(pixels, viewportDimension, maxScrollExtent);
    if (correction != 0) {
      super.correctBy(correction);
      return false;
    }
    return super.applyContentDimensions(minScrollExtent, maxScrollExtent);
  }
}

/// The composer with a draft of its own: send hands the text over and clears
/// the field once the call completes, and keeps it when the call throws. It
/// also holds the one picked image: choosing another replaces it, so it can
/// never hold two.
class _ThreadComposer extends StatefulWidget {
  const _ThreadComposer({
    required this.connection,
    required this.onSend,
    this.onPickImage,
    this.onPasteImages,
    this.onDiscardPicked,
    this.onSendPicked,
    this.onStartRecording,
    this.onCancelRecording,
    this.onSendRecording,
    this.onPreviewLink,
    this.onSendLinked,
    this.onSendPickedLinked,
  });

  final ConnectionView connection;
  final Future<void> Function(String text) onSend;
  final Future<PickOutcome?> Function()? onPickImage;

  /// Paste: images the keyboard inserted into the field, through the store's
  /// one gate (CANT-356). Passed with [onPickImage], under the same predicate.
  final Future<PickOutcome> Function(List<PastedImage> images)? onPasteImages;
  final void Function(PickedImage image)? onDiscardPicked;
  final Future<void> Function(String text, PickedImage image)? onSendPicked;
  final Future<RecordStart> Function()? onStartRecording;
  final Future<void> Function()? onCancelRecording;
  final Future<void> Function()? onSendRecording;
  final Future<LinkPreviewView?> Function(String url)? onPreviewLink;
  final Future<void> Function(String text, LinkPreviewView preview)? onSendLinked;
  final Future<void> Function(String text, PickedImage image, LinkPreviewView preview)? onSendPickedLinked;

  @override
  State<_ThreadComposer> createState() => _ThreadComposerState();
}

class _ThreadComposerState extends State<_ThreadComposer> {
  final _draft = TextEditingController();
  var _sending = false;
  var _picking = false;
  PickedImage? _picked;
  String? _notice;
  // The attach zone (CANT-356): client-local view state, like the web's. The
  // refusal line lives inside it while it is open.
  var _zoneOpen = false;
  PickRefused? _zoneRefusal;
  final _addFocus = FocusNode(debugLabel: 'ADD');
  final _chooseFocus = FocusNode(debugLabel: 'CHOOSE FILE');
  DateTime? _recordingSince;
  Timer? _clock;

  // The link chip. [_linkUrl] is the draft's first URL while one is being
  // fetched or held; [_preview] is null while the fetch runs. The chip is not
  // drawn until the fetch has been in flight [_previewGrace] ([_chipDue]), so a
  // refusal that answers at once never flashes one (CANT-399), and a fast card
  // arrives straight as the card. [_done] holds every URL this draft has
  // already settled, dismissed or empty or arrived: none is fetched twice in
  // one draft.
  String? _linkUrl;
  LinkPreviewView? _preview;
  bool _chipDue = false;
  Timer? _fetchTimer;
  Timer? _graceTimer;
  final _done = <String>{};

  /// How long a fetch is in flight before its chip is drawn; the web's
  /// `PREVIEW_GRACE_MS`, and the two agree.
  static const _previewGrace = Duration(milliseconds: 300);

  bool get _previews => widget.onPreviewLink != null && widget.onSendLinked != null;

  @override
  void initState() {
    super.initState();
    _draft.addListener(_draftChanged);
  }

  @override
  void didUpdateWidget(_ThreadComposer old) {
    super.didUpdateWidget(old);
    // The gate dropped (offline, terminal): a zone that cannot attach closes.
    if (_zoneOpen && widget.onPickImage == null) {
      _zoneOpen = false;
      _zoneRefusal = null;
    }
  }

  void _draftChanged() {
    if (!_previews) return;
    final url = firstUrl(_draft.text);
    if (url == _linkUrl) return;
    _fetchTimer?.cancel();
    _graceTimer?.cancel();
    if (url == null || _done.contains(url)) {
      // The URL left the text (or is one this draft has settled): the chip
      // leaves with it.
      if (_linkUrl != null) setState(() => _linkUrl = _preview = null);
      return;
    }
    // The fetch starts when the URL has stopped changing, so typing a URL does
    // not ask the server about every prefix of it, and the chip (host parsed
    // locally, title to come) is drawn once that fetch has outlasted the grace.
    setState(() {
      _linkUrl = url;
      _preview = null;
      _chipDue = false;
    });
    _fetchTimer = Timer(const Duration(milliseconds: 600), () => _fetch(url));
  }

  Future<void> _fetch(String url) async {
    _graceTimer = Timer(_previewGrace, () {
      if (mounted && _linkUrl == url && _preview == null) setState(() => _chipDue = true);
    });
    LinkPreviewView? got;
    try {
      got = await widget.onPreviewLink!(url);
    } on Object {
      got = null;
    }
    if (!mounted || _linkUrl != url) return;
    _graceTimer?.cancel();
    _done.add(url);
    setState(() {
      // An empty or failed fetch removes the chip itself: the same exit as the
      // dismiss, and the draft sends as plain text.
      if (got == null || got.isEmpty) {
        _linkUrl = null;
      } else {
        _preview = got;
      }
    });
  }

  void _dismissLink() {
    _fetchTimer?.cancel();
    _graceTimer?.cancel();
    setState(() {
      if (_linkUrl != null) _done.add(_linkUrl!);
      _linkUrl = _preview = null;
    });
  }

  @override
  void dispose() {
    _fetchTimer?.cancel();
    _graceTimer?.cancel();
    _draft.removeListener(_draftChanged);
    _clock?.cancel();
    // Leaving the thread mid-recording ends it: nothing on screen owns the
    // platform recorder, and its temporary file would otherwise stay.
    if (_recordingSince != null) widget.onCancelRecording?.call();
    _draft.dispose();
    _addFocus.dispose();
    _chooseFocus.dispose();
    super.dispose();
  }

  Future<void> _record() async {
    if (_recordingSince != null || _sending) return;
    final started = await widget.onStartRecording!();
    if (!mounted) return;
    switch (started) {
      case RecordRefused(:final message):
        setState(() => _notice = message);
      case RecordingStarted():
        setState(() {
          _notice = null;
          // The zone does not come back when the take ends (M-ATT-04).
          _zoneOpen = false;
          _zoneRefusal = null;
          _recordingSince = DateTime.now();
        });
        _clock = Timer.periodic(const Duration(milliseconds: 250), (_) => setState(() {}));
    }
  }

  void _endRecording() {
    _clock?.cancel();
    _clock = null;
    _recordingSince = null;
  }

  Future<void> _cancelRecording() async {
    await widget.onCancelRecording?.call();
    if (mounted) setState(_endRecording);
  }

  Future<void> _sendRecording() async {
    if (_sending) return;
    _sending = true;
    try {
      await widget.onSendRecording?.call();
      if (mounted) setState(() => _endRecording());
    } on AttachRefused catch (e) {
      // Nothing was written; the recording is over either way.
      if (mounted) {
        setState(() {
          _endRecording();
          _notice = e.message;
        });
      }
    } on Object {
      if (mounted) setState(_endRecording);
    } finally {
      _sending = false;
    }
  }

  /// ADD: opens or closes the zone. Closing by ADD leaves focus on ADD.
  void _toggleZone() {
    if (_zoneOpen) {
      _closeZone();
      return;
    }
    setState(() {
      _zoneOpen = true;
      _zoneRefusal = null;
    });
    WidgetsBinding.instance.addPostFrameCallback((_) {
      if (mounted && _zoneOpen) _chooseFocus.requestFocus();
    });
  }

  void _closeZone() {
    if (!_zoneOpen) return;
    setState(() {
      _zoneOpen = false;
      _zoneRefusal = null;
    });
    _addFocus.requestFocus();
  }

  /// What a pick or a paste came to, the one place both are read: a held image
  /// closes the zone; a refusal is one line in the open zone (replacing the
  /// last) or, with the zone closed, the notice beside the field.
  void _settle(PickOutcome? outcome) {
    if (!mounted) return;
    switch (outcome) {
      case Picked(:final image):
        final previous = _picked;
        if (previous != null && previous.path != image.path) widget.onDiscardPicked?.call(previous);
        setState(() {
          _picked = image;
          _notice = null;
          _zoneOpen = false;
          _zoneRefusal = null;
        });
      case PickRefused r:
        setState(() {
          if (_zoneOpen) {
            _zoneRefusal = r;
          } else {
            _notice = r.message;
          }
        });
      case null:
        break;
    }
  }

  Future<void> _attach() async {
    if (_picking) return;
    _picking = true;
    try {
      _settle(await widget.onPickImage?.call());
    } finally {
      _picking = false;
    }
  }

  Future<void> _paste(KeyboardInsertedContent content) async {
    final paste = widget.onPasteImages;
    final bytes = content.data;
    if (paste == null || bytes == null || _picking) return;
    final sub = content.mimeType.split('/').last.split(RegExp(r'[+;]')).first;
    _picking = true;
    try {
      _settle(await paste([PastedImage(bytes: bytes, name: 'pasted.${sub.isEmpty ? 'image' : sub}')]));
    } finally {
      _picking = false;
    }
  }

  Future<void> _send() async {
    // A second tap while the first is being stored would compose it twice.
    if (_sending) return;
    final text = _draft.text;
    final image = _picked;
    final sendPicked = widget.onSendPicked;
    // Sent while the chip was still fetching, a message goes out as plain
    // text and never gains a card; with a settled preview it carries it. A
    // held image with no settled preview sends as the image alone; with one, and
    // a send that carries both, as both.
    final preview = _preview;
    final sendLinked = widget.onSendLinked;
    _sending = true;
    try {
      if (image != null && preview != null && widget.onSendPickedLinked != null) {
        await widget.onSendPickedLinked!(text, image, preview);
      } else if (image != null && sendPicked != null) {
        await sendPicked(text, image);
      } else if (preview != null && sendLinked != null && image == null) {
        await sendLinked(text, preview);
      } else {
        await widget.onSend(text);
      }
      if (!mounted) return;
      setState(() {
        if (_draft.text == text) _draft.clear();
        if (identical(_picked, image)) _picked = null;
        _notice = null;
        if (_draft.text.isEmpty) {
          _fetchTimer?.cancel();
          _graceTimer?.cancel();
          _linkUrl = _preview = null;
          _done.clear();
        }
      });
    } on AttachRefused catch (e) {
      // Nothing was written, and the draft and the image stay where they were.
      if (mounted) setState(() => _notice = e.message);
    } on Object {
      // The draft stays where it was typed.
    } finally {
      _sending = false;
    }
  }

  @override
  Widget build(BuildContext context) => PopScope(
        // System back closes an open zone first and returns focus to ADD.
        canPop: !_zoneOpen,
        onPopInvokedWithResult: (didPop, _) {
          if (!didPop) _closeZone();
        },
        child: _composer(),
      );

  Widget _composer() => Composer(
        connection: widget.connection,
        controller: _draft,
        onSend: _send,
        onAttach: widget.onPickImage == null ? null : _toggleZone,
        addOpen: _zoneOpen,
        addFocus: _addFocus,
        zone: _zoneOpen && _recordingSince == null
            ? AttachZone(chooseFocus: _chooseFocus, onChoose: _attach, canPaste: widget.onPasteImages != null, refusal: _zoneRefusal)
            : null,
        onInsertedContent: widget.onPasteImages == null || widget.onPickImage == null ? null : _paste,
        attachment: _picked?.name,
        onRemoveAttachment: () {
          final gone = _picked;
          if (gone != null) widget.onDiscardPicked?.call(gone);
          setState(() => _picked = null);
        },
        link: _linkUrl == null || (!_chipDue && _preview == null) || (_picked != null && widget.onSendPickedLinked == null) ? null : HeldLink(host: linkHost(_linkUrl!), title: _preview?.cleanTitle, fetching: _preview == null),
        onRemoveLink: _dismissLink,
        notice: _notice,
        onRecord: widget.onStartRecording == null ? null : _record,
        recording: _recordingSince == null ? null : DateTime.now().difference(_recordingSince!),
        onCancelRecording: _cancelRecording,
        onSendRecording: _sendRecording,
      );
}

/// A labelled hairline: the date separator, and the "N NEW" rule.
class _Rule extends StatelessWidget {
  const _Rule({super.key, required this.label, required this.color, required this.line, required this.top, required this.bottom});

  final String label;
  final Color color;
  final Color line;
  final double top;
  final double bottom;

  @override
  Widget build(BuildContext context) {
    return Padding(
      padding: EdgeInsets.fromLTRB(CatenaryMetrics.s4, top, CatenaryMetrics.s4, bottom),
      child: Row(
        children: [
          Text(
            label,
            style: TextStyle(fontFamily: fontMono, fontSize: 10, height: 1.2, letterSpacing: 1.2, color: color),
          ),
          const SizedBox(width: 12),
          Expanded(child: Container(height: 1, color: line)),
        ],
      ),
    );
  }
}

/// One author's run of messages.
class MessageGroup extends StatelessWidget {
  const MessageGroup({super.key, required this.group, required this.memberCount, this.onRetry, this.onDiscard, this.onOpenLink});

  final GroupRow group;
  final int memberCount;

  /// RETRY and DELETE on a failed message of the group, given its `client_id`.
  final Future<void> Function(String clientId)? onRetry;
  final Future<void> Function(String clientId)? onDiscard;

  /// Opens a link card's URL.
  final void Function(String url)? onOpenLink;

  @override
  Widget build(BuildContext context) {
    final t = CatenaryTokens.of(context);
    final first = group.first;
    final mine = first.mine;
    // The mark is the group's newest message's: it is the one still moving. A
    // failed send in the group outranks it, though: the outbox does not stop
    // at a failed entry, so a later message in the same run can go through,
    // and the failure must not be hidden behind it.
    final newest = group.messages.last;
    final failed = mine && group.messages.any((m) => m.status == MessageStatus.failed);
    return Container(
      key: ValueKey('group-${first.id}'),
      margin: EdgeInsets.only(top: mine ? 8 : 0, bottom: mine ? 6 : 0),
      decoration: BoxDecoration(
        // Own messages: a one-step surface lift, never a bubble. A failed
        // send carries the fault color on its leading edge.
        color: mine ? t.surfaceLift : null,
        border: failed ? Border(left: BorderSide(color: t.signalFault, width: 2)) : null,
      ),
      padding: EdgeInsets.fromLTRB(failed ? 14 : 16, mine ? 12 : 2, 16, mine ? 8 : 2),
      child: Column(
        crossAxisAlignment: CrossAxisAlignment.start,
        children: [
          Row(
            children: [
              Expanded(
                child: Row(
                  children: [
                    Container(
                      width: 18,
                      height: 18,
                      alignment: Alignment.center,
                      color: mine ? t.accentWire : t.surfaceAvatar,
                      child: Text(
                        initials(first.authorName),
                        style: TextStyle(fontFamily: fontMono, fontSize: 8.5, height: 1, color: mine ? t.onAccent : t.textBright),
                      ),
                    ),
                    const SizedBox(width: 8),
                    Flexible(
                      child: Text(
                        mine ? 'You' : first.authorName,
                        maxLines: 1,
                        overflow: TextOverflow.ellipsis,
                        style: TextStyle(
                          fontFamily: fontSans,
                          fontSize: 13,
                          height: 18 / 13,
                          fontWeight: FontWeight.w600,
                          color: mine ? t.accentWire : t.textPrimary,
                        ),
                      ),
                    ),
                    const SizedBox(width: 8),
                    Text(
                      clockTime(first.at),
                      style: TextStyle(
                        fontFamily: fontMono,
                        fontSize: 10,
                        height: 14 / 10,
                        color: t.textDim,
                        fontFeatures: const [FontFeature.tabularFigures()],
                      ),
                    ),
                  ],
                ),
              ),
              if (mine)
                StatusMark(
                  key: const ValueKey('group-status'),
                  status: failed ? MessageStatus.failed : newest.status,
                  retrying: !failed && newest.retrying,
                ),
            ],
          ),
          for (final m in group.messages)
            _Measured(
              messageId: m.id,
              anchor: _keyOf(m),
              child: Column(
                mainAxisSize: MainAxisSize.min,
                crossAxisAlignment: CrossAxisAlignment.start,
                children: [
                  ..._body(t, m),
                  // RETRY and DELETE sit under the message they act on.
                  if (mine && m.status == MessageStatus.failed)
                    _FailedActions(
                      reason: m.failure,
                      onRetry: onRetry == null ? null : () => onRetry!(m.id),
                      onDiscard: onDiscard == null ? null : () => onDiscard!(m.id),
                    ),
                ],
              ),
            ),
        ],
      ),
    );
  }

  /// A URL in the text is underlined in the meta color and left exactly as
  /// pasted: the text is the sender's, and the card beneath is an addition.
  Widget _bodyText(CatenaryTokens t, String text) {
    final style = TextStyle(fontFamily: fontSans, fontSize: 15, height: 24 / 15, color: t.textPrimary);
    final parts = urlParts(text);
    if (!parts.any((p) => p.isUrl)) return Text(text, style: style);
    return Text.rich(
      TextSpan(children: [
        for (final p in parts)
          TextSpan(
            text: p.text,
            style: p.isUrl ? TextStyle(decoration: TextDecoration.underline, decorationColor: t.textMeta) : null,
          ),
      ]),
      style: style,
    );
  }

  List<Widget> _body(CatenaryTokens t, ThreadMessage m) {
    final text = m.text;
    final voice = m.voice;
    final image = m.image;
    return [
      if (voice != null)
        Padding(
          padding: const EdgeInsets.only(top: 8),
          child: VoiceNoteBlock(
            voice: voice,
            // Nothing is transcribing a note the server has not been sent
            // (CANT-252, the conversation.dart preview rule).
            unsent: m.mine &&
                (m.status == MessageStatus.failed || m.status == MessageStatus.queued || m.status == MessageStatus.sending),
          ),
        ),
      if (text != null && text.isNotEmpty)
        Padding(
          padding: EdgeInsets.only(top: voice != null ? 6 : 3),
          child: _bodyText(t, text),
        ),
      // An empty preview draws no card: the URL in the text stands alone.
      if (m.link != null && !m.link!.isEmpty)
        Padding(
          padding: const EdgeInsets.only(top: 8, bottom: 4),
          child: LinkCard(
            key: ValueKey('link-card-${m.id}'),
            link: m.link!,
            // One step off the row it sits on.
            ground: m.mine ? t.surfaceBase : t.surfaceRail,
            onOpen: onOpenLink,
          ),
        ),
      if (image != null)
        Padding(
          padding: const EdgeInsets.only(top: 8, bottom: 4),
          child: ImageBlock(image: image),
        ),
    ];
  }
}

/// RETRY and DELETE on a failed send, 44px tall (M11): the one place the
/// narrow layout spends more vertical space than desktop, because a mis-tap
/// here deletes a message.
class _FailedActions extends StatelessWidget {
  const _FailedActions({this.reason, this.onRetry, this.onDiscard});

  final String? reason;
  final VoidCallback? onRetry;
  final VoidCallback? onDiscard;

  @override
  Widget build(BuildContext context) {
    final t = CatenaryTokens.of(context);
    final label = TextStyle(fontFamily: fontMono, fontSize: 10, letterSpacing: 1.2);
    return Column(
      crossAxisAlignment: CrossAxisAlignment.start,
      children: [
        if (reason != null)
          Padding(
            padding: const EdgeInsets.only(top: 4),
            child: Text(
              reason!,
              style: TextStyle(fontFamily: fontMono, fontSize: 10, height: 14 / 10, color: t.signalFault),
            ),
          ),
        const SizedBox(height: 9),
        Row(
          children: [
            GestureDetector(
              key: const ValueKey('failed-retry'),
              behavior: HitTestBehavior.opaque,
              onTap: onRetry,
              child: Container(
                height: 44,
                alignment: Alignment.center,
                color: t.signalFault,
                padding: const EdgeInsets.symmetric(horizontal: 14),
                child: Text('RETRY', style: label.copyWith(color: t.onAccent)),
              ),
            ),
            const SizedBox(width: 8),
            GestureDetector(
              key: const ValueKey('failed-delete'),
              behavior: HitTestBehavior.opaque,
              onTap: onDiscard,
              child: Container(
                height: 44,
                alignment: Alignment.center,
                decoration: BoxDecoration(border: Border.all(color: t.surfaceAvatar)),
                padding: const EdgeInsets.symmetric(horizontal: 14),
                child: Text('DELETE', style: label.copyWith(color: t.textSecondary)),
              ),
            ),
          ],
        ),
      ],
    );
  }
}

/// What the strip reads for a `ready` transcript with no words in it. The
/// web's `VoiceNote.vue` draws the same label, and its test reads it from this
/// line (CANT-236).
const noSpeechLabel = 'NO SPEECH';

/// A voice note: play, the server's waveform, the length — and under a
/// hairline, the transcript, clamped to two lines until it is expanded (M9).
/// `EXPAND · 96 W` is counted from the transcript's own text, so it cannot
/// lie.
class VoiceNoteBlock extends StatefulWidget {
  const VoiceNoteBlock({super.key, required this.voice, this.unsent = false});

  final VoiceNote voice;

  /// One of your own that has not reached the server: no transcription job
  /// exists, so no strip is drawn under the player.
  final bool unsent;

  @override
  State<VoiceNoteBlock> createState() => _VoiceNoteBlockState();
}

class _VoiceNoteBlockState extends State<VoiceNoteBlock> {
  var _expanded = false;

  @override
  Widget build(BuildContext context) {
    final t = CatenaryTokens.of(context);
    final v = widget.voice;
    final transcript = v.transcript;
    final small = TextStyle(fontFamily: fontMono, fontSize: 9, height: 12 / 9);
    final Widget? strip = widget.unsent ? null : switch (v.status) {
      TranscriptStatus.pending => _pending(t, small, v.eta),
      // No pulse and no accent: nothing is running, and nothing here is tappable.
      TranscriptStatus.failed => _verdict(t, small, 'NO TRANSCRIPT'),
      // A finished job that found no words (CANT-236 ruling 0): the failed
      // strip's shape under a label of its own, decided by the same count
      // EXPAND prints, so there is never an `EXPAND · 0 W`.
      TranscriptStatus.ready when transcript != null && countWords(transcript) == 0 => _verdict(t, small, noSpeechLabel),
      TranscriptStatus.ready when transcript != null => _transcript(t, small, transcript),
      TranscriptStatus.ready || TranscriptStatus.unknown => null,
    };
    return Container(
      decoration: BoxDecoration(
        color: t.surfaceLift,
        border: Border.all(color: t.lineEdge),
      ),
      child: Column(
        crossAxisAlignment: CrossAxisAlignment.stretch,
        children: [
          Padding(
            padding: const EdgeInsets.symmetric(horizontal: 12, vertical: 10),
            child: Row(
              children: [
                // Drawn disabled: playback is not built, and an accent square
                // is a promise (one copper accent, and playing is one of its
                // four meanings).
                Container(
                  key: const ValueKey('voice-play'),
                  width: 32,
                  height: 32,
                  alignment: Alignment.center,
                  decoration: BoxDecoration(color: t.surfaceBase, border: Border.all(color: t.lineInner)),
                  child: GlyphIcon(Glyph.play, color: t.textDisabled, size: 10),
                ),
                const SizedBox(width: 10),
                Expanded(
                  child: Waveform(peaks: v.peaks, rest: transcript == null ? t.waveRestDim : t.waveRest, on: t.accentWire),
                ),
                const SizedBox(width: 10),
                Text(
                  clock(v.duration),
                  style: TextStyle(
                    fontFamily: fontMono,
                    fontSize: 10.5,
                    height: 14 / 10.5,
                    color: t.textSecondary,
                    fontFeatures: const [FontFeature.tabularFigures()],
                  ),
                ),
              ],
            ),
          ),
          // What the server said of the transcript, and nothing more:
          // TRANSCRIBING only while the job is pending, NO TRANSCRIPT once it
          // has failed, and no strip for a state this build does not know
          // (CANT-220 rulings 5 and 6).
          if (strip != null)
            Container(
              decoration: BoxDecoration(
                border: Border(top: BorderSide(color: t.lineInner)),
              ),
              padding: const EdgeInsets.fromLTRB(12, 9, 12, 11),
              child: strip,
            ),
        ],
      ),
    );
  }

  /// A strip that is one word about the job and nothing to tap.
  Widget _verdict(CatenaryTokens t, TextStyle small, String label) =>
      Text(label, style: small.copyWith(letterSpacing: 1.26, color: t.textMeta));

  /// A pending transcript (frame 04 B): the pulse, the word, the server's
  /// estimate when it sent one, and two skeleton lines. Each skeleton line
  /// sits in a slot one transcript line tall under the same 6px gap, so the
  /// strip is exactly as tall as the collapsed two-line transcript that
  /// replaces it and the thread does not jump when it lands.
  Widget _pending(CatenaryTokens t, TextStyle small, Duration? eta) {
    Widget line(double width, Duration delay) => SizedBox(
          height: 19,
          child: Align(
            alignment: Alignment.centerLeft,
            child: FractionallySizedBox(
              widthFactor: width,
              child: Pulse.shimmer(delay: delay, child: Container(height: 9, color: t.surfaceRaised)),
            ),
          ),
        );
    return Column(
      key: const ValueKey('transcript-pending'),
      crossAxisAlignment: CrossAxisAlignment.start,
      children: [
        Row(
          children: [
            Pulse(
              period: const Duration(milliseconds: 1300),
              child: Container(key: const ValueKey('transcript-pulse'), width: 5, height: 5, color: t.accentWire),
            ),
            const SizedBox(width: 8),
            Text(
              eta == null ? 'TRANSCRIBING' : 'TRANSCRIBING · ~${eta.inSeconds} S',
              style: small.copyWith(letterSpacing: 1.26, color: t.accentDim),
            ),
          ],
        ),
        const SizedBox(height: 6),
        KeyedSubtree(key: const ValueKey('transcript-skeleton-1'), child: line(0.88, Duration.zero)),
        KeyedSubtree(key: const ValueKey('transcript-skeleton-2'), child: line(0.58, const Duration(milliseconds: 300))),
      ],
    );
  }

  /// The ready transcript: its header, and the text clamped to two lines
  /// until it is expanded.
  Widget _transcript(CatenaryTokens t, TextStyle small, String transcript) {
    return Column(
        crossAxisAlignment: CrossAxisAlignment.start,
        children: [
          GestureDetector(
            key: const ValueKey('transcript-toggle'),
            behavior: HitTestBehavior.opaque,
            onTap: () => setState(() => _expanded = !_expanded),
            child: Row(
              children: [
                Text('TRANSCRIPT', style: small.copyWith(letterSpacing: 1.26, color: t.textMeta)),
                const SizedBox(width: 8),
                Expanded(child: Container(height: 1, color: t.lineInner)),
                const SizedBox(width: 8),
                Text(
                  _expanded ? 'COLLAPSE' : 'EXPAND · ${countWords(transcript)} W',
                  style: small.copyWith(letterSpacing: 0.9, color: t.accentWire),
                ),
              ],
            ),
          ),
          const SizedBox(height: 6),
          Text(
            transcript,
            maxLines: _expanded ? null : 2,
            overflow: _expanded ? TextOverflow.visible : TextOverflow.ellipsis,
            style: TextStyle(fontFamily: fontSans, fontSize: 13, height: 19 / 13, color: t.textSecondary),
          ),
        ],
      );
  }
}

/// An image, edge to edge within the 16px padding, capped at 320 tall (M10) —
/// a portrait photo should not eat a whole screen of scroll. Until its bytes
/// are loaded this is its placeholder, at the photo's own aspect ratio so
/// nothing moves when they arrive, over the filename and pixel size.
class ImageBlock extends StatelessWidget {
  const ImageBlock({super.key, required this.image});

  final ImageAttachment image;

  @override
  Widget build(BuildContext context) {
    final t = CatenaryTokens.of(context);
    final footer = TextStyle(fontFamily: fontMono, fontSize: 9, height: 12 / 9, color: t.textMeta);
    return Container(
      decoration: BoxDecoration(
        color: t.surfaceLift,
        border: Border.all(color: t.lineEdge),
      ),
      child: Column(
        crossAxisAlignment: CrossAxisAlignment.stretch,
        children: [
          ConstrainedBox(
            constraints: const BoxConstraints(maxHeight: 320),
            child: AspectRatio(
              aspectRatio: image.width / image.height,
              child: ClipRect(
                child: CustomPaint(
                  painter: _HatchPainter(t.surfaceRaised, t.surfaceLift),
                  child: Center(
                    child: Text(
                      'PHOTO',
                      style: TextStyle(fontFamily: fontMono, fontSize: 10, letterSpacing: 1.2, color: t.textPlaceholder),
                    ),
                  ),
                ),
              ),
            ),
          ),
          Container(
            decoration: BoxDecoration(
              border: Border(top: BorderSide(color: t.lineInner)),
            ),
            padding: const EdgeInsets.symmetric(horizontal: 8, vertical: 5),
            child: Row(
              mainAxisAlignment: MainAxisAlignment.spaceBetween,
              children: [
                Text(image.filename, style: footer),
                Text('${image.width}×${image.height}', style: footer.copyWith(fontFeatures: const [FontFeature.tabularFigures()])),
              ],
            ),
          ),
        ],
      ),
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
