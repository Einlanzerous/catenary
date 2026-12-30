// The pictures on disk (CANT-465; CANT-449 rulings 4 and 5): one directory in
// the app's cache, capped at 200 MiB, a file per storage key and variant.
//
// A CACHE IS ONE ENROLLMENT'S. The directory records whose it is, the account
// and the device, and is emptied when it is opened for another. A device id is
// minted by enrolling, so a re-enrollment of the same account empties it too,
// whether or not the app lived long enough to erase it then. The check is made
// on open and not hooked to the journal's claim, which a push wake can make
// first.
//
// IT IS NOT STORAGE. Every failure here is a miss: the picture is fetched
// again. A cache that cannot be emptied for a new owner is not used at all.

import 'dart:io';
import 'dart:typed_data';

const pictureCacheBytes = 200 * 1024 * 1024;

const _ownerFile = '.owner';

/// What a file name may be before it is too long for the file system.
const _maxName = 200;

/// The file a picture is kept in: its storage key, with whatever a file name
/// cannot hold percent-encoded, `.` included, so no key can name a directory, a
/// temporary file or the owner's. Null for a key too long to keep.
String? pictureFileName(String key, {required bool thumb}) {
  final name = '${Uri.encodeComponent(key).replaceAll('.', '%2E')}${thumb ? '.thumb' : ''}';
  return name.isEmpty || name.length > _maxName ? null : name;
}

final class PictureCache {
  PictureCache._(this._dir, this._owner, this.maxBytes, this._sizes);

  final Directory _dir;
  final String _owner;
  final int maxBytes;

  /// Name to size, least recently used first.
  final Map<String, int> _sizes;
  var _closed = false;

  /// The cache in [path] for [owner], emptied first if it was anybody else's.
  /// Null when the directory cannot be made ready.
  static PictureCache? open(String path, {required String owner, int maxBytes = pictureCacheBytes}) {
    try {
      final dir = Directory(path);
      if (_ownerOf(dir) != owner) {
        if (!eraseAt(path)) return null;
        _claim(dir, owner);
      }
      final found = <(DateTime, String, int)>[];
      for (final f in dir.listSync().whereType<File>()) {
        final name = f.uri.pathSegments.last;
        if (name == _ownerFile) continue;
        // A write a kill cut short.
        if (name.endsWith('.tmp')) {
          f.deleteSync();
          continue;
        }
        final stat = f.statSync();
        found.add((stat.modified, name, stat.size));
      }
      found.sort((a, b) => a.$1.compareTo(b.$1));
      final cache = PictureCache._(dir, owner, maxBytes, {for (final (_, name, size) in found) name: size});
      cache._evict();
      return cache;
    } on FileSystemException {
      return null;
    }
  }

  static String? _ownerOf(Directory dir) {
    try {
      return File('${dir.path}/$_ownerFile').readAsStringSync();
    } on FileSystemException {
      return null;
    }
  }

  static void _claim(Directory dir, String owner) {
    dir.createSync(recursive: true);
    File('${dir.path}/$_ownerFile').writeAsStringSync(owner, flush: true);
  }

  /// Removes the directory and everything in it. False when something is left.
  static bool eraseAt(String path) {
    try {
      final dir = Directory(path);
      if (dir.existsSync()) dir.deleteSync(recursive: true);
      return true;
    } on FileSystemException {
      return false;
    }
  }

  File _file(String name) => File('${_dir.path}/$name');

  /// Whether [name] is kept, without reading it.
  bool has(String name) => !_closed && _sizes.containsKey(name);

  Uint8List? read(String name) {
    if (_closed || !_sizes.containsKey(name)) return null;
    try {
      final file = _file(name);
      final bytes = file.readAsBytesSync();
      if (bytes.isEmpty) {
        remove(name);
        return null;
      }
      _sizes[name] = _sizes.remove(name)!;
      // So the order survives a restart.
      file.setLastModifiedSync(DateTime.now());
      return bytes;
    } on FileSystemException {
      // The system clears a cache directory when it wants the room.
      _sizes.remove(name);
      return null;
    }
  }

  /// Keeps [bytes] under [name]. SYNCHRONOUS, so nothing can end the session
  /// between the check that it is open and the file landing.
  void write(String name, Uint8List bytes) {
    if (_closed || bytes.length > maxBytes) return;
    try {
      if (!_dir.existsSync()) {
        _sizes.clear();
        _claim(_dir, _owner);
      }
      final tmp = _file('$name.tmp')..writeAsBytesSync(bytes);
      tmp.renameSync(_file(name).path);
      _sizes.remove(name);
      _sizes[name] = bytes.length;
      _evict();
    } on FileSystemException {
      // A full disk. The picture is drawn from memory and fetched next time.
    }
  }

  void remove(String name) {
    if (_closed) return;
    _sizes.remove(name);
    try {
      _file(name).deleteSync();
    } on FileSystemException {
      // Already gone.
    }
  }

  void _evict() {
    var total = _sizes.values.fold(0, (a, b) => a + b);
    for (final name in _sizes.keys.toList()) {
      if (total <= maxBytes) return;
      total -= _sizes.remove(name)!;
      try {
        _file(name).deleteSync();
      } on FileSystemException {
        // Already gone.
      }
    }
  }

  /// Reads and writes nothing from here on.
  void close() => _closed = true;
}
