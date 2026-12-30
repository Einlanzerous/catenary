// The account screen, the device sheet and the rename screen (CANT-398):
// M-ACC-01 and M-ACC-02 of section 11, `Catenary Web Client.dc.html`. The
// web's twin is web/src/components/AccountView.vue, and the states the narrow
// frames do not draw (loading, load failed, only this device, a failed change)
// are its ACC-04 and ACC-05.
//
// The header is the display name and the tile and nothing else (CANT-365
// ruling 5). The rename screen is not drawn: one field and SAVE (ruling 1).
// REVOKE is filled in text.primary and is never red (call 38).

import 'dart:convert';

import 'package:flutter/material.dart';

import 'metrics.dart';
import 'store/connection.dart';
import 'store/devices.dart';
import 'tokens.dart';
import 'widgets/connection_banner.dart';
import 'widgets/pulse.dart';

/// Who the screen is about, and the banner's state. Read again on every
/// rebuild, so both follow the store.
typedef AccountOwner = ({String name, String initials, ConnectionView connection});

class AccountScreen extends StatefulWidget {
  const AccountScreen({
    super.key,
    required this.devices,
    required this.owner,
    required this.store,
    required this.clock,
    this.onSignedOut,
    this.onRetry,
    this.onReenroll,
  });

  /// This visit's list. The screen loads it, and disposes of it.
  final AccountDevices devices;
  final AccountOwner Function() owner;

  /// What [owner] listens to.
  final Listenable store;
  final DateTime Function() clock;

  /// This device was signed out: it has to be enrolled again.
  final VoidCallback? onSignedOut;
  final VoidCallback? onRetry;
  final VoidCallback? onReenroll;

  @override
  State<AccountScreen> createState() => _AccountScreenState();
}

class _AccountScreenState extends State<AccountScreen> {
  @override
  void initState() {
    super.initState();
    widget.devices.load();
  }

  @override
  void dispose() {
    widget.devices.dispose();
    super.dispose();
  }

  /// M-ACC-02: the sheet asks, and is the confirmation.
  Future<void> _open(DeviceView d) async {
    final t = CatenaryTokens.of(context);
    final dark = Theme.of(context).brightness == Brightness.dark;
    final choice = await showModalBottomSheet<_SheetChoice>(
      context: context,
      isScrollControlled: true,
      useSafeArea: true,
      elevation: 0,
      backgroundColor: t.surfaceRail,
      // The frame's scrim is the dark canvas at .6. A light one dims with the
      // text token, or it would wash the screen out instead.
      barrierColor: dark ? t.surfaceBase.withValues(alpha: 0.6) : t.textPrimary.withValues(alpha: 0.3),
      shape: Border(top: BorderSide(color: t.lineEdge)),
      builder: (_) => DeviceSheet(device: d, now: widget.clock()),
    );
    if (!mounted || choice == null) return;
    switch (choice) {
      case _SheetChoice.rename:
        final name = await Navigator.of(context).push(MaterialPageRoute<String>(builder: (_) => RenameDeviceScreen(name: d.name)));
        if (!mounted || name == null || name == d.name) return;
        await widget.devices.rename(d.id, name);
      case _SheetChoice.revoke:
        await widget.devices.revoke(d.id);
      case _SheetChoice.signOut:
        final done = await widget.devices.signOut();
        if (done && mounted) widget.onSignedOut?.call();
    }
  }

  @override
  Widget build(BuildContext context) {
    final t = CatenaryTokens.of(context);
    return Scaffold(
      backgroundColor: t.surfaceBase,
      body: SafeArea(
        child: ListenableBuilder(
          listenable: Listenable.merge([widget.devices, widget.store]),
          builder: (context, _) {
            final owner = widget.owner();
            return Column(
              crossAxisAlignment: CrossAxisAlignment.stretch,
              children: [
                const _BackBar('Account'),
                ConnectionBanner(connection: owner.connection, onRetry: widget.onRetry, onReenroll: widget.onReenroll),
                Expanded(
                  // No stretch at the ends of the list.
                  child: ScrollConfiguration(
                    behavior: ScrollConfiguration.of(context).copyWith(overscroll: false),
                    child: ListView(
                      padding: EdgeInsets.zero,
                      physics: const ClampingScrollPhysics(),
                      children: [_who(t, owner), ..._devices(t)],
                    ),
                  ),
                ),
              ],
            );
          },
        ),
      ),
    );
  }

  Widget _who(CatenaryTokens t, AccountOwner owner) => Padding(
        padding: const EdgeInsets.symmetric(horizontal: CatenaryMetrics.s4, vertical: 18),
        child: Row(
          children: [
            Container(
              width: 44,
              height: 44,
              alignment: Alignment.center,
              color: t.surfaceAvatar,
              child: Text(owner.initials, style: TextStyle(fontFamily: fontMono, fontSize: 10.5, color: t.textBright)),
            ),
            const SizedBox(width: 14),
            Expanded(
              child: Text(
                owner.name,
                key: const ValueKey('account-name'),
                style: TextStyle(fontFamily: fontSans, fontSize: 17, fontWeight: FontWeight.w500, color: t.textPrimary),
              ),
            ),
          ],
        ),
      );

  List<Widget> _devices(CatenaryTokens t) {
    final devices = widget.devices;
    final failure = devices.loadFailure;
    final live = devices.live;
    final now = widget.clock();
    final label = TextStyle(fontFamily: fontMono, fontSize: 10, height: 1.2, letterSpacing: 1.6, color: t.textSecondary);
    final say = CatenaryType.secondary.style.copyWith(color: t.textSecondary);
    return [
      if (devices.notice != null)
        Padding(
          padding: const EdgeInsets.fromLTRB(CatenaryMetrics.s4, 0, CatenaryMetrics.s4, CatenaryMetrics.s3),
          child: Text(
            devices.notice!,
            key: const ValueKey('account-notice'),
            style: CatenaryType.secondary.style.copyWith(color: t.textPrimary),
          ),
        ),
      Container(
        decoration: BoxDecoration(border: Border(top: BorderSide(color: t.lineHair))),
        padding: const EdgeInsets.fromLTRB(CatenaryMetrics.s4, 10, CatenaryMetrics.s4, CatenaryMetrics.s2),
        child: Row(
          mainAxisAlignment: MainAxisAlignment.spaceBetween,
          children: [
            Text('SIGNED-IN DEVICES', style: label),
            if (devices.loaded) Text('${live.length}', style: label.copyWith(letterSpacing: 0, color: t.textDim)),
          ],
        ),
      ),
      if (failure != null)
        // ACC-05: what happened, and that nothing changed.
        _Panel(
          child: Padding(
            padding: const EdgeInsets.all(CatenaryMetrics.s4),
            child: Column(
              crossAxisAlignment: CrossAxisAlignment.start,
              children: [
                Text('Couldn’t load your devices.', style: TextStyle(fontFamily: fontSans, fontSize: 14, color: t.textPrimary)),
                const SizedBox(height: CatenaryMetrics.s1),
                Text(failure.text, style: say),
                if (failure.code != null) Text(failure.code!, style: CatenaryType.meta.style.copyWith(color: t.textSecondary)),
                const SizedBox(height: CatenaryMetrics.s3),
                _OutlineButton(key: const ValueKey('account-retry'), label: 'RETRY', onTap: devices.busy ? null : devices.load),
              ],
            ),
          ),
        )
      else if (!devices.loaded)
        const _Skeleton()
      else ...[
        _Panel(
          child: Column(
            crossAxisAlignment: CrossAxisAlignment.stretch,
            children: [
              for (final d in live)
                _DeviceRow(key: ValueKey('device-${d.id}'), device: d, now: now, onTap: devices.busy ? null : () => _open(d)),
              for (final d in devices.revoked) _DeviceRow(key: ValueKey('device-${d.id}'), device: d, now: now),
              if (live.length == 1 && devices.others == 0)
                Container(
                  decoration: BoxDecoration(border: Border(top: BorderSide(color: t.lineFaint))),
                  padding: const EdgeInsets.all(CatenaryMetrics.s4),
                  child: Text('No other devices. Anything you sign in on shows up here.', style: say),
                ),
            ],
          ),
        ),
        // CANT-432: the add-a-device control goes here, under the list.
        if (devices.others > 0)
          Padding(
            padding: const EdgeInsets.all(CatenaryMetrics.s4),
            child: Column(
              crossAxisAlignment: CrossAxisAlignment.stretch,
              children: [
                _OutlineButton(
                  key: const ValueKey('account-sign-out-others'),
                  label: 'SIGN OUT EVERYWHERE ELSE',
                  onTap: devices.busy ? null : devices.revokeOthers,
                ),
                const SizedBox(height: CatenaryMetrics.s2),
                // Call 39: it says how many it hits.
                Text(
                  'Revokes the ${devices.others} other ${devices.others == 1 ? 'device' : 'devices'}. This one stays signed in.',
                  style: say,
                ),
              ],
            ),
          ),
      ],
    ];
  }
}

/// `‹ BACK`, a centered title and nothing on the right.
class _BackBar extends StatelessWidget {
  const _BackBar(this.title);

  final String title;

  @override
  Widget build(BuildContext context) {
    final t = CatenaryTokens.of(context);
    return Container(
      height: 56,
      decoration: BoxDecoration(color: t.surfaceRail, border: Border(bottom: BorderSide(color: t.lineHair))),
      child: Row(
        children: [
          Semantics(
            button: true,
            child: GestureDetector(
              key: const ValueKey('account-back'),
              behavior: HitTestBehavior.opaque,
              onTap: () => Navigator.of(context).maybePop(),
              child: SizedBox(
                width: 88,
                height: 56,
                child: Padding(
                  padding: const EdgeInsets.only(left: 14),
                  child: Align(
                    alignment: Alignment.centerLeft,
                    child: Text('‹ BACK', style: TextStyle(fontFamily: fontMono, fontSize: 10.5, letterSpacing: 1.47, color: t.textPrimary)),
                  ),
                ),
              ),
            ),
          ),
          Expanded(
            child: Text(
              title,
              textAlign: TextAlign.center,
              style: TextStyle(fontFamily: fontSans, fontSize: 15, fontWeight: FontWeight.w600, color: t.textPrimary),
            ),
          ),
          const SizedBox(width: 88),
        ],
      ),
    );
  }
}

class _Panel extends StatelessWidget {
  const _Panel({super.key, required this.child});

  final Widget child;

  @override
  Widget build(BuildContext context) => ColoredBox(color: CatenaryTokens.of(context).surfaceRail, child: child);
}

/// ACC-05, loading: two rows of bars, not a spinner.
class _Skeleton extends StatelessWidget {
  const _Skeleton();

  @override
  Widget build(BuildContext context) {
    final t = CatenaryTokens.of(context);
    final still = MediaQuery.disableAnimationsOf(context);
    Widget bar(double width, double height) {
      final box = Container(width: width, height: height, color: t.lineEdge);
      return still ? Opacity(opacity: 0.6, child: box) : Pulse.shimmer(child: box);
    }

    Widget row(double a, double b) => Container(
          height: 64,
          decoration: BoxDecoration(border: Border(top: BorderSide(color: t.lineFaint))),
          padding: const EdgeInsets.symmetric(horizontal: CatenaryMetrics.s4),
          child: Column(
            mainAxisAlignment: MainAxisAlignment.center,
            crossAxisAlignment: CrossAxisAlignment.start,
            children: [bar(a, 12), const SizedBox(height: 9), bar(b, 9)],
          ),
        );
    return _Panel(
      key: const ValueKey('account-loading'),
      child: Column(crossAxisAlignment: CrossAxisAlignment.stretch, children: [row(140, 230), row(90, 180)]),
    );
  }
}

/// A 64px row. A revoked one is history: dimmed, and it opens nothing.
class _DeviceRow extends StatelessWidget {
  const _DeviceRow({super.key, required this.device, required this.now, this.onTap});

  final DeviceView device;
  final DateTime now;
  final VoidCallback? onTap;

  @override
  Widget build(BuildContext context) {
    final t = CatenaryTokens.of(context);
    final d = device;
    final meta = TextStyle(fontFamily: fontMono, fontSize: 10.5, height: 15 / 10.5, letterSpacing: 0.63, color: t.textSecondary);
    return Semantics(
      button: !d.revoked,
      child: GestureDetector(
        behavior: HitTestBehavior.opaque,
        onTap: onTap,
        child: Container(
          constraints: const BoxConstraints(minHeight: 64),
          decoration: BoxDecoration(border: Border(top: BorderSide(color: t.lineFaint))),
          padding: const EdgeInsets.symmetric(horizontal: CatenaryMetrics.s4, vertical: 10),
          child: Row(
            children: [
              Expanded(
                child: Column(
                  crossAxisAlignment: CrossAxisAlignment.start,
                  children: [
                    Wrap(
                      spacing: 10,
                      runSpacing: CatenaryMetrics.s1,
                      crossAxisAlignment: WrapCrossAlignment.center,
                      children: [
                        Text(
                          d.name,
                          style: TextStyle(
                            fontFamily: fontSans,
                            fontSize: 14,
                            fontWeight: d.revoked ? FontWeight.w400 : FontWeight.w600,
                            color: d.revoked ? t.textSecondary : t.textPrimary,
                          ),
                        ),
                        if (d.isThis && !d.revoked)
                          Container(
                            padding: const EdgeInsets.symmetric(horizontal: 5, vertical: 1),
                            decoration: BoxDecoration(border: Border.all(color: t.accentWire)),
                            child: Text(
                              'THIS DEVICE',
                              style: TextStyle(fontFamily: fontMono, fontSize: 9.5, letterSpacing: 1.14, color: t.accentWire),
                            ),
                          ),
                      ],
                    ),
                    const SizedBox(height: CatenaryMetrics.s1),
                    Text.rich(
                      TextSpan(
                        text: d.metaLine(now),
                        children: [
                          if (d.unused(now)) ...[
                            const TextSpan(text: ' · '),
                            // Call 36: stale is flagged in text.primary.
                            TextSpan(text: 'UNUSED 30+ DAYS', style: TextStyle(color: t.textPrimary)),
                          ],
                        ],
                      ),
                      style: meta,
                    ),
                  ],
                ),
              ),
              if (!d.revoked) ...[
                const SizedBox(width: CatenaryMetrics.s3),
                ExcludeSemantics(child: Text('›', style: TextStyle(fontFamily: fontMono, fontSize: 14, color: t.textSecondary))),
              ],
            ],
          ),
        ),
      ),
    );
  }
}

enum _SheetChoice { rename, revoke, signOut }

/// M-ACC-02. This device is signed out, not revoked (call 35).
class DeviceSheet extends StatelessWidget {
  const DeviceSheet({super.key, required this.device, required this.now});

  final DeviceView device;
  final DateTime now;

  @override
  Widget build(BuildContext context) {
    final t = CatenaryTokens.of(context);
    final d = device;
    return SafeArea(
      top: false,
      child: SingleChildScrollView(
        physics: const ClampingScrollPhysics(),
        padding: const EdgeInsets.fromLTRB(CatenaryMetrics.s4, 18, CatenaryMetrics.s4, 30),
        child: Column(
          crossAxisAlignment: CrossAxisAlignment.stretch,
          children: [
            Center(child: Container(width: 36, height: 3, color: t.waveRest)),
            const SizedBox(height: CatenaryMetrics.s4),
            Text(d.name, style: TextStyle(fontFamily: fontSans, fontSize: 16, fontWeight: FontWeight.w600, color: t.textPrimary)),
            const SizedBox(height: CatenaryMetrics.s1),
            Text(d.metaLine(now), style: TextStyle(fontFamily: fontMono, fontSize: 10.5, color: t.textSecondary)),
            const SizedBox(height: 18),
            _Button(
              key: const ValueKey('sheet-rename'),
              onTap: () => Navigator.of(context).pop(_SheetChoice.rename),
              decoration: BoxDecoration(color: t.surfaceBase, border: Border.all(color: t.lineEdge)),
              alignment: Alignment.centerLeft,
              child: Text('Rename', style: TextStyle(fontFamily: fontSans, fontSize: 15, color: t.textPrimary)),
            ),
            const SizedBox(height: 10),
            _Button(
              key: const ValueKey('sheet-revoke'),
              onTap: () => Navigator.of(context).pop(d.isThis ? _SheetChoice.signOut : _SheetChoice.revoke),
              decoration: BoxDecoration(color: t.textPrimary),
              child: Text(
                d.isThis ? 'SIGN OUT' : 'REVOKE THIS DEVICE',
                style: TextStyle(fontFamily: fontMono, fontSize: 11, letterSpacing: 1.54, color: t.surfaceBase),
              ),
            ),
            const SizedBox(height: 10),
            Text(
              d.isThis
                  ? 'This device has to be enrolled again to come back.'
                  : 'It’s signed out at once and has to be enrolled again to come back.',
              style: TextStyle(fontFamily: fontSans, fontSize: 12.5, height: 18 / 12.5, color: t.textSecondary),
            ),
          ],
        ),
      ),
    );
  }
}

/// A 48px square button. Material's are not used here: their fill is the
/// accent, and this screen spends the accent on THIS DEVICE alone.
class _Button extends StatelessWidget {
  const _Button({super.key, required this.child, required this.decoration, required this.onTap, this.alignment = Alignment.center});

  final Widget child;
  final BoxDecoration decoration;
  final VoidCallback? onTap;
  final Alignment alignment;

  @override
  Widget build(BuildContext context) => Semantics(
        button: true,
        enabled: onTap != null,
        child: GestureDetector(
          behavior: HitTestBehavior.opaque,
          onTap: onTap,
          child: Container(
            constraints: const BoxConstraints(minHeight: 48),
            padding: const EdgeInsets.symmetric(horizontal: 14),
            decoration: decoration,
            child: Align(alignment: alignment, heightFactor: 1, child: child),
          ),
        ),
      );
}

class _OutlineButton extends StatelessWidget {
  const _OutlineButton({super.key, required this.label, required this.onTap});

  final String label;
  final VoidCallback? onTap;

  @override
  Widget build(BuildContext context) {
    final t = CatenaryTokens.of(context);
    return _Button(
      onTap: onTap,
      decoration: BoxDecoration(border: Border.all(color: t.lineEdge)),
      child: Text(
        label,
        style: TextStyle(fontFamily: fontMono, fontSize: 10.5, letterSpacing: 1.47, color: onTap == null ? t.textDisabled : t.textPrimary),
      ),
    );
  }
}

/// The pushed one-field screen (CANT-365 ruling 1), built from the enrollment
/// screen's device-name field. Pops the trimmed name, or nothing.
class RenameDeviceScreen extends StatefulWidget {
  const RenameDeviceScreen({super.key, required this.name});

  final String name;

  @override
  State<RenameDeviceScreen> createState() => _RenameDeviceScreenState();
}

class _RenameDeviceScreenState extends State<RenameDeviceScreen> {
  late final _name = TextEditingController.fromValue(
    TextEditingValue(text: widget.name, selection: TextSelection.collapsed(offset: widget.name.length)),
  );

  @override
  void initState() {
    super.initState();
    _name.addListener(() => setState(() {}));
  }

  @override
  void dispose() {
    _name.dispose();
    super.dispose();
  }

  String get _trimmed => _name.text.trim();
  bool get _tooLong => utf8.encode(_trimmed).length > maxDeviceNameBytes;
  bool get _ready => _trimmed.isNotEmpty && !_tooLong;

  void _save() {
    if (_ready) Navigator.of(context).pop(_trimmed);
  }

  @override
  Widget build(BuildContext context) {
    final t = CatenaryTokens.of(context);
    return Scaffold(
      backgroundColor: t.surfaceBase,
      body: SafeArea(
        child: Column(
          crossAxisAlignment: CrossAxisAlignment.stretch,
          children: [
            const _BackBar('Rename'),
            Expanded(
              child: SingleChildScrollView(
                physics: const ClampingScrollPhysics(),
                padding: const EdgeInsets.all(CatenaryMetrics.s4),
                child: Column(
                  crossAxisAlignment: CrossAxisAlignment.stretch,
                  children: [
                    Text('DEVICE NAME', style: CatenaryType.label.tracked.copyWith(color: t.textMeta)),
                    const SizedBox(height: CatenaryMetrics.s2),
                    TextField(
                      key: const ValueKey('rename-field'),
                      controller: _name,
                      autofocus: true,
                      autocorrect: false,
                      enableSuggestions: false,
                      textInputAction: TextInputAction.done,
                      onSubmitted: (_) => _save(),
                      style: CatenaryType.body.style.copyWith(color: t.textPrimary),
                    ),
                    if (_tooLong) ...[
                      const SizedBox(height: CatenaryMetrics.s2),
                      Text('That name is too long.', style: CatenaryType.secondary.style.copyWith(color: t.textPrimary)),
                    ],
                    const SizedBox(height: CatenaryMetrics.s4),
                    _OutlineButton(key: const ValueKey('rename-save'), label: 'SAVE', onTap: _ready ? _save : null),
                  ],
                ),
              ),
            ),
          ],
        ),
      ),
    );
  }
}
