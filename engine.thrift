namespace * abstraction.provider.engine
// oa-engine.json, an engine package's manifest: the package's builder writes
// it, and OA's installer and model host read it to install and launch the
// engine.
// Engine packages (provider kit CONTRACT.md "Engine packages", KIT-PK1..PK3;
// designs/0.9.0/engine-adoption.md section 3.3; architect rulings 2026-11-24
// item 46, point 3, as item 47 amends it). An engine package carries one
// EngineManifest in its oa-engine.json. The manifest is modality-neutral:
// serves names the services, parts the model set's shape.
encoding json { escape="minimal" indent="2" map_keys="utf8-bytes" numbers="integer-decimal" opaque="verbatim" terminator="newline" duplicate_keys="refuse" depth_limit="64" }
refusal {
 1: malformed(stage="grammar")
 2: bad_string(stage="grammar")
 3: number_spelling(stage="grammar")
 4: wrong_type(stage="grammar")
 5: depth_exceeded(stage="grammar")
 6: duplicate_key(stage="grammar")
 7: duplicate_field(stage="structure")
 8: unknown_field(stage="structure")
 9: missing_field(stage="structure")
 10: bad_enum(stage="structure")
 11: bad_value(stage="structure")
 12: trailing_bytes(stage="document")
}

// The largest oa-engine.json a reader accepts.
const i32 max_manifest_bytes = 1048576

typedef string Token(length="1..128",pattern="ascii_lower_token")
typedef string FileName(length="1..128",pattern="no_control")
typedef string Sha256(length="64..64",pattern="ascii_lower_token")
// The name of one kit binding option.
typedef string ProfileKey(length="1..64",pattern="ascii_name")
// A resource cost unit word of RES-L9.
typedef string CostUnit(length="1..64",pattern="ascii_name")
// A request extension key the engine examines.
typedef string ExtensionKey(length="1..128",pattern="no_control")

// One command-line word.
typedef string ArgumentWord(length="1..1024",pattern="no_control")
// An EngineFact.id an engine package provides.
typedef string EngineID(length="1..64",pattern="no_control")

// EngineBindingKind is how the engine is reached: oa-ipc
// serves the registered services over OA's frame protocol on the inherited
// endpoint, http-inherited serves HTTP on that endpoint until the engine's
// IPC server lands, and loopback is the legacy kind for closed engines.
// http-path: the engine binds an AF_UNIX path in INF-EL2's launch folder and
// serves HTTP there; the launcher binds each connection to the engine's tree
// with BindUnixServer. Interim, for a reviewed llamacpp build alone.
// oa-engine: the engine serves the engine interface's handlers through OA's
// engine SDK on the channel its launcher hands it in ABSTRACTION_ENGINE
// (KIT-EI5).
enum EngineBindingKind { 1: oa_ipc(wire="oa-ipc") 2: http_inherited(wire="http-inherited") 3: loopback 4: http_path(wire="http-path") 5: oa_engine(wire="oa-engine") }(unknown="refuse",reader="act")
// Kit names the reviewed kit binding whose launch and request checks the
// launcher applies.
enum Kit { 1: llamacpp 2: sdcpp 3: whispercpp 4: kokoro 5: torch }(unknown="refuse",reader="act")
// EngineBackend is the compute backend a build runs on.
enum EngineBackend { 1: vulkan 2: hip 3: cuda 4: metal 5: cpu 6: npu }(unknown="refuse",reader="act")
// LoanKind is one way a part reaches the engine, as loan.thrift's Delivery
// and DeviceHandle spell it, or path: a read-only grant on the verified
// files. promise: the engine can take a part before its bytes have arrived
// and waits on its ready pipe.
enum LoanKind { 1: mapping 2: bytes 3: device_vk_nt(wire="device:vk_nt") 4: device_vk_fd(wire="device:vk_fd") 5: device_hip_ipc(wire="device:hip_ipc") 6: device_cuda_vmm(wire="device:cuda_vmm") 7: device_d3d12_heap(wire="device:d3d12_heap") 8: device_dmabuf(wire="device:dmabuf") 9: device_metal_shared(wire="device:metal_shared") 10: path 11: promise }(unknown="refuse",reader="act")
// Processor is the device whose memory a launch leases.
enum Processor { 1: gpu 2: cpu 3: npu }(unknown="refuse",reader="act")

struct EngineBinding {
 1: required EngineBindingKind kind
 2: optional Kit kit(omit="absent")
 3: optional string reason(length="..256",pattern="no_control",omit="zero")
}(unknown_fields="refuse",doc="How the engine is reached. kind is oa-ipc, oa-engine, http-inherited, http-path or loopback; kit, when present, names the reviewed kit binding whose launch and request checks apply. A package without kit gets the generic checks of the contracts it serves. reason says why the engine is reached on an interim or legacy binding, as one sentence a person reads in the engine's Technical details. It is required for http-inherited, http-path and loopback, and refused for oa-ipc and oa-engine.")

struct PackageFile {
 1: required FileName path
 2: required i64 size(range="0..9223372036854775807")
 3: required Sha256 sha256
}(unknown_fields="refuse",doc="One file of a build by its path in the engine folder, its size in bytes and its lower-case hexadecimal SHA-256.")

struct PackageArchive {
 1: required FileName name
 2: required i64 size(range="1..9223372036854775807")
 3: required Sha256 sha256
 4: optional string url(length="..2048",pattern="no_control",omit="zero")
 5: optional string source_commit(length="..64",pattern="ascii_lower_token",omit="zero")
}(unknown_fields="refuse",doc="One archive a build installs from, by basename, size and SHA-256. url and source_commit name where the publisher publishes it and the reviewed source commit; OA's own reduced archive carries neither.")

struct Redistributable {
 1: required string name(length="1..256",pattern="no_control")
 2: required string version(length="1..64",pattern="ascii_name")
 3: required string folder(length="1..256",pattern="no_control")
 4: required list<PackageFile> files(length="1..64")
}(unknown_fields="refuse",doc="A runtime the build deploys app-locally beside the engine, such as a Visual C++ redistributable: its name, version and source folder, and each file it supplies.")

struct EngineBuild {
 1: required Token os
 2: required Token arch
 3: required EngineBackend backend
 4: optional list<Token> targets(length="..32",omit="zero")
 5: required FileName program
 6: required list<PackageFile> files(length="1..128")
 7: optional Redistributable runtime(omit="absent")
 8: optional PackageArchive archive(omit="absent")
 9: optional PackageArchive bundle(omit="absent")
 10: optional list<FileName> excluded(length="..128",omit="zero")
 11: optional string review(length="..512",pattern="no_control",omit="zero")
}(unknown_fields="refuse",doc="One build of the engine for an operating system (windows, linux, macos), an architecture (x64, arm64) and a backend, with its device targets. program is the file of files that is started. The engine folder holds exactly files and runtime's files. archive is the publisher's archive and bundle OA's reduced archive of exactly those files; excluded lists the publisher's entries the security review keeps out. review names the security review that recorded files.")

struct ArgumentGroup {
 1: required list<ArgumentWord> words(length="1..16")
}(unknown_fields="refuse",doc="Arguments that travel together. A word may hold {endpoint}, {part:<role>}, {context}, {slots}, {threads} or {option:<name>}; a group naming an absent optional part is dropped.")

struct PartShape {
 1: required Token role
 2: required list<Token> formats(length="1..16")
 3: required bool required
 4: required list<LoanKind> loans(length="..16")
}(unknown_fields="refuse",doc="One part of the model set the engine takes: its role (storage STO-N1, STO-N9), the formats it reads, whether a launch needs it, and the ways it can receive it, in order of preference.")

struct EngineResources {
 1: required Processor device
 2: optional i64 base(range="0..9223372036854775807",omit="absent")
 3: optional map<CostUnit,json> costs(length="..16",omit="zero")
 4: optional i64 peak(range="0..9223372036854775807",omit="absent")
 5: optional i64 memory_limit(range="0..9223372036854775807",omit="absent")
}(unknown_fields="refuse",doc="What a launch leases (RES-L9): the device, the base bytes, and per-unit costs keyed by unit (weight_byte, context_token, slot, megapixel, frame, audio_second, batch_token). peak is a measured peak commit in bytes and memory_limit the per-process limit a launch needs.")

struct EngineLimits {
 1: optional i32 install_folder_max_utf16(omit="zero",range="1..32767")
}(unknown_fields="refuse",doc="Limits the engine's files place on where it is installed. install_folder_max_utf16 is the longest path, in UTF-16 code units, of the folder the engine's program runs from; Setup refuses a longer install folder and names the limit.")

struct EngineManifest {
 1: required string name(length="1..128",pattern="ascii_name")
 2: required string version(length="1..64",pattern="ascii_name")
 3: required string publisher(length="1..256",pattern="no_control")
 4: required list<FileName> serves(length="1..32")
 5: required EngineBinding binding
 6: required list<EngineBuild> builds(length="1..8")
 7: optional list<ArgumentGroup> arguments(length="..64",omit="zero")
 8: required list<PartShape> parts(length="..32")
 9: optional EngineResources resources(omit="absent")
 10: optional map<ProfileKey,json> profile(length="..64",omit="zero")
 11: optional list<ExtensionKey> supported_extensions(omit="zero",length="..64")
 12: optional EngineLimits limits(omit="absent")
 13: optional map<Token,FileName> folders(omit="zero",length="..16")
 14: optional list<EngineID> engine_ids(omit="zero",length="..16")
}(document="true",unknown_fields="refuse",doc="One engine package's manifest, the package's oa-engine.json (provider kit KIT-PK1). name, version and publisher identify the package. serves names the services the engine serves by wire name, as its registration lists them. binding says how it is reached, builds pins its files per platform and backend, arguments and parts shape its launch, resources what the launch leases, and profile holds the kit binding's options. supported_extensions are the request extension keys the engine examines for the profiles of the contracts it serves, which its registration declares for each of those profiles. limits are what its files require of its install folder. folders names folders relative to the package root, such as site-packages, whose root the installer records for the installed package. engine_ids are the EngineFact.id values the package provides; the installer resolves a model offer's engine to the one package that lists it. A reader older than any of these fields refuses a manifest that sets it, so only packages that need them set them.")
