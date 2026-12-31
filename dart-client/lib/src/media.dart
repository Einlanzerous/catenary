/// Fetching a picture (CANT-465): one `GET /device-media/{key}` with this
/// device's bearer, and the rules for what follows a refusal (CANT-449's plan,
/// approach).
///
/// WHERE THE TOKEN GOES. Only a served URL that starts `/media/` is fetched,
/// only at the enrolled origin, and no redirect is followed. An absolute URL,
/// another path, or one that walks out of `/device-media/` yields no request at
/// all. The token is in the `Authorization` header and nowhere else.
///
/// NOTHING HERE IS LOGGED, and nothing a request threw is passed on: a `dart:io`
/// exception names the URL, and the URL carries the signature.
///
/// NOTHING RETRIES ON A TIMER. The edge bans an address that hammers refusals,
/// so each failure says when the picture may be asked for again:
///
///   403, 404             never
///   401, not repaired,   once the stored access token differs from the one
///   or a second 401      refused; until then NO picture is asked for with it
///   anything else        after [MediaFetcher.retryFailed]: connectivity
///                        returned, or the conversation was reopened
///
/// THE REFRESH IS THE GATED ONE. A picture scrolling into view is the client
/// acting on its own initiative, so it is `beforeDial`, which CANT-127 bounds,
/// and never `refreshIfDue`. A Catenary `401` on a picture is Catenary having
/// answered (`answered`); a `200` is not, because it says nothing about the
/// refresh chain.
library;

import 'dart:async';
import 'dart:convert';
import 'dart:typed_data';

import 'credential.dart';
import 'io_seams.dart';
import 'seams.dart';

const _servedPrefix = '/media/';
const _devicePrefix = '/device-media/';

/// The most a picture may be. Above the server's 16 MiB upload cap with room
/// for re-encoding.
const maxMediaBytes = 48 * 1024 * 1024;

/// How long a request may go without a byte before it is given up.
const mediaStallMs = 30000;

/// One picture to fetch: a served media URL checked and turned into the
/// request's. Only [MediaFetcher.ref] makes one.
final class MediaRef {
  const MediaRef._(this._url, this.key, this.thumb);

  final Uri _url;

  /// The URL's path after `/media/`, as served: the storage key. Opaque. It
  /// carries no signature.
  final String key;
  final bool thumb;

  /// What a refusal is remembered under: the signature too, so a URL signed
  /// afresh is asked again.
  String get _id => _url.toString();
}

/// Why a picture was not had.
enum MediaFailure {
  /// The server will not serve it: asking again cannot help.
  gone,

  /// Catenary refused the access token and no other is held yet.
  unauthorized,

  /// No usable answer: the network, the server, or something in between.
  unavailable,

  /// The fetcher was closed.
  closed,
}

sealed class MediaResult {
  const MediaResult();
}

final class MediaFetched extends MediaResult {
  const MediaFetched(this.bytes);

  final Uint8List bytes;
}

final class MediaFailed extends MediaResult {
  const MediaFailed(this.why);

  final MediaFailure why;
}

typedef MediaProgress = void Function(int received, int? total);

final class _Flight {
  final listeners = <MediaProgress>[];
  late final Future<MediaResult> result;
}

/// One session's fetcher: it holds what has been refused, so it lives as long
/// as the credential it fetches with.
final class MediaFetcher {
  MediaFetcher({required String baseUrl, required CredentialSeam credential, MediaFetch? fetch, Timers timers = const SystemTimers()})
      : _origin = Uri.parse(baseUrl.replaceFirst(RegExp(r'/+$'), '')),
        _cred = credential,
        _fetch = fetch ?? ioMediaFetch,
        _timers = timers;

  final Uri _origin;
  final CredentialSeam _cred;
  final MediaFetch _fetch;
  final Timers _timers;

  final _gone = <String>{};
  final _failed = <String>{};
  final _forced = <String>{};
  final _flights = <String, _Flight>{};
  final _aborts = <Completer<void>>{};

  /// The access token Catenary refused on a picture; null for none.
  String? _refused;
  Future<void>? _proactive;
  Future<bool>? _repairing;
  var _closed = false;

  /// The request for [served], a media URL as the wire carries it, or null for
  /// anything else. [thumb] asks for an image's thumbnail.
  MediaRef? ref(String served, {bool thumb = false}) {
    if (!served.startsWith(_servedPrefix)) return null;
    final Uri url;
    try {
      url = Uri.parse('$_origin$_devicePrefix${served.substring(_servedPrefix.length)}${thumb ? '&v=thumb' : ''}');
    } on FormatException {
      return null;
    }
    // Checked on the PARSED url, which is what is sent: `..` and `%2e%2e` are
    // resolved by now.
    final base = '${_origin.path}$_devicePrefix';
    if (url.scheme != _origin.scheme ||
        url.host != _origin.host ||
        url.port != _origin.port ||
        url.userInfo != _origin.userInfo ||
        url.hasFragment ||
        !url.path.startsWith(base) ||
        url.path.length == base.length) {
      return null;
    }
    return MediaRef._(url, url.path.substring(base.length), thumb);
  }

  /// The bytes of [ref], or why not. Calls for the same picture share one
  /// request. Never throws.
  Future<MediaResult> fetch(MediaRef ref, {MediaProgress? onProgress}) {
    final id = ref._id;
    var flight = _flights[id];
    if (flight == null) {
      flight = _flights[id] = _Flight();
      final f = flight;
      f.result = _run(ref, f).whenComplete(() => _flights.remove(id));
    }
    if (onProgress != null) flight.listeners.add(onProgress);
    return flight.result;
  }

  /// Connectivity returned, or a conversation was reopened: what failed for
  /// want of an answer may be asked for again.
  void retryFailed() => _failed.clear();

  /// A person asked for [ref] again: whatever was remembered against it, a
  /// refusal included, is forgotten, so the next [fetch] goes out. Nothing calls
  /// this by itself.
  ///
  /// A refusal of the access token is the one mark that is not this picture's
  /// alone: [pairMoved] reads it for every picture. So it is not cleared here;
  /// this picture's next fetch is let past it, once, and sends the request.
  void retry(MediaRef ref) {
    _gone.remove(ref._id);
    _failed.remove(ref._id);
    _forced.add(ref._id);
  }

  /// [ref]'s bytes turned out to be no picture: it is not asked for again.
  void giveUp(MediaRef ref) => _gone.add(ref._id);

  /// True once, when the pair has moved past the token a picture was refused
  /// with: what was left undrawn may be asked for again.
  bool pairMoved() {
    final refused = _refused;
    final held = _cred.heldToken;
    if (refused == null || held == null || held == refused) return false;
    _refused = null;
    return true;
  }

  /// Ends every request in flight and makes no more.
  void close() {
    _closed = true;
    for (final a in _aborts.toList()) {
      if (!a.isCompleted) a.complete();
    }
  }

  Future<MediaResult> _run(MediaRef ref, _Flight flight) async {
    final id = ref._id;
    final forced = _forced.remove(id);
    if (_closed) return const MediaFailed(MediaFailure.closed);
    if (_gone.contains(id)) return const MediaFailed(MediaFailure.gone);
    if (_failed.contains(id)) return const MediaFailed(MediaFailure.unavailable);
    MediaResult unavailable() {
      if (_closed) return const MediaFailed(MediaFailure.closed);
      _failed.add(id);
      return const MediaFailed(MediaFailure.unavailable);
    }

    // One proactive refresh for the pictures arriving together. Held or failed,
    // the request goes out with the held pair, as a dial does.
    try {
      await (_proactive ??= _cred.beforeDial().whenComplete(() => _proactive = null));
    } catch (_) {
      // The seam must not throw; if it does, the held pair is still there.
    }

    Credential cred;
    try {
      if (_closed) return const MediaFailed(MediaFailure.closed);
      cred = await _cred.current();
    } catch (_) {
      return unavailable();
    }

    var retried = false;
    while (true) {
      if (_closed) return const MediaFailed(MediaFailure.closed);
      if (cred.accessToken == _refused && !forced) return const MediaFailed(MediaFailure.unauthorized);
      final MediaAnswer res;
      try {
        res = await _send(ref, cred.accessToken, flight);
      } on MediaTooLarge {
        _gone.add(id);
        return const MediaFailed(MediaFailure.gone);
      } catch (_) {
        return unavailable();
      }
      if (_closed) return const MediaFailed(MediaFailure.closed);

      if (isCatenaryUnauthorized(res.status, utf8.decode(res.bytes, allowMalformed: true))) {
        _cred.answered();
        if (!retried && await _repair(cred)) {
          retried = true;
          try {
            cred = await _cred.current();
          } catch (_) {
            return unavailable();
          }
          continue;
        }
        _refused = cred.accessToken;
        return const MediaFailed(MediaFailure.unauthorized);
      }
      if (res.status == 403 || res.status == 404) {
        _gone.add(id);
        return const MediaFailed(MediaFailure.gone);
      }
      // An empty body or a page of text is a hop's answer, not a picture.
      if (res.status != 200 || res.bytes.isEmpty || (res.headers['content-type'] ?? '').startsWith('text/')) return unavailable();
      return MediaFetched(res.bytes);
    }
  }

  /// One repair for every `401` waiting on it: true when a retry is worth it.
  Future<bool> _repair(Credential presented) {
    // Already tried for this token and not repaired.
    if (presented.accessToken == _refused) return Future.value(false);
    return _repairing ??= () async {
      try {
        // Rotated while the request was out: nothing to repair.
        if ((await _cred.current()).accessToken != presented.accessToken) return true;
        return await _cred.onSyncUnauthorized(presented);
      } catch (_) {
        return false;
      }
    }()
        .whenComplete(() => _repairing = null);
  }

  Future<MediaAnswer> _send(MediaRef ref, String token, _Flight flight) async {
    final abort = Completer<void>();
    _aborts.add(abort);
    Object? timer;
    void arm() {
      _timers.clearTimeout(timer);
      timer = _timers.setTimeout(() {
        if (!abort.isCompleted) abort.complete();
      }, mediaStallMs);
    }

    arm();
    try {
      return await Future.any([
        _fetch(MediaExchange(
          url: ref._url,
          headers: {'Authorization': 'Bearer $token'},
          abort: abort.future,
          maxBytes: maxMediaBytes,
          onProgress: (received, total) {
            arm();
            for (final fn in flight.listeners.toList()) {
              try {
                fn(received, total);
              } catch (_) {
                // A listener's fault is not the request's.
              }
            }
          },
        )),
        abort.future.then<MediaAnswer>((_) => throw TimeoutException('media: no response')),
      ]);
    } finally {
      _timers.clearTimeout(timer);
      _aborts.remove(abort);
    }
  }
}
