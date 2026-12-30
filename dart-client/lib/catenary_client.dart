/// The Catenary client's protocol half (CANT-42): a module-for-module twin of
/// web/src/transport and web/src/outbox, over real SQLite files.
///
/// NO FLUTTER. Nothing under this package imports `package:flutter`, `dart:ui`
/// or a Flutter plugin, so a plain `dart` executable can host it as a driver
/// (CANT-46 ruling 0). Everything a platform has to supply reaches it through
/// a seam. Wire types are `catenary_wire`'s generated ones and are never
/// written by hand here.
library;

export 'src/backoff.dart';
export 'src/closes.dart';
export 'src/conversations_api.dart';
export 'src/credential.dart';
export 'src/credential_store.dart';
export 'src/db.dart';
export 'src/devices_api.dart';
export 'src/enroll.dart';
export 'src/faults.dart';
export 'src/hold.dart';
export 'src/image_check.dart';
export 'src/io_seams.dart';
export 'src/journal.dart';
export 'src/link_preview.dart';
export 'src/lock.dart';
export 'src/media.dart';
export 'src/outbox/coordination.dart';
export 'src/outbox/media.dart';
export 'src/outbox/outbox.dart';
export 'src/outbox/projection.dart';
export 'src/outbox/store.dart';
export 'src/outbox/transport_adapter.dart';
export 'src/outbox/types.dart';
export 'src/pairchange.dart';
export 'src/project.dart';
export 'src/push_api.dart';
export 'src/read_marks.dart';
export 'src/read_rule.dart';
export 'src/refresh.dart';
export 'src/refused.dart';
export 'src/seams.dart';
export 'src/sqlite_journal.dart';
export 'src/status.dart';
export 'src/sync_once.dart';
export 'src/terminal.dart';
export 'src/transport.dart';
export 'src/upload.dart';
