namespace * abstraction.provider.engine.base
include "../abstraction-storage/lend2.thrift"
// The shared base of every engine type, abstraction.provider/engine@1
// (architect ruling 2026-12-12, engine interface, rulings 1, 4, 8 and 10;
// provider kit CONTRACT.md "The engine interface", KIT-EI1..EI5). An engine
// author implements the Base handlers with OA's engine SDK and serves them
// beside its type's handlers. The SDK reaches OA over the channel its
// launcher hands it and announces readiness in its first frame; the author
// sees records, the language's streams and mapped memory. A lent model stays storage's Loan (lend2.thrift, lend@2):
// the channel carries a reference to the lent document, and the handler gets
// a Model whose parts are read-only views.
encoding thrift_compact {}

// An engine service's wire name, as a call and ready name it.
typedef string ServiceName(length="1..128")

// The wire name an engine manifest's serves lists for this base.
const string engine_service = "abstraction.provider/engine@1"
// The largest single value that rides a frame; a larger one travels in
// mapped memory. Frames follow IPC-F1 and identity's ipc_default_max_frame,
// and every record a frame carries fits one with frame_reserve bytes to
// spare for the frame's own fields.
const i32 inline_limit = 65536
// The bytes of a frame kept for its own fields around the record it carries.
const i32 frame_reserve = 4096
// The alignment of every lent region. Metal's bytesNoCopy, Windows section
// views and mmap map an aligned region in place.
const i32 region_alignment = 65536
// The service an engine's ready frame lists when it paces its input streams
// with credit frames (KIT-EI6).
const string flow_service = "abstraction.provider/engine-flow@1"

// DoneReason is how a call without a result of its own ended.
enum DoneReason { finished = 1, cancelled = 2, refused = 3, failed = 4, unsupported = 5 }(unknown="grant",reader="validate")

// FaultKind is what failed beneath every request the engine holds.
enum FaultKind { device_lost = 1, out_of_memory = 2, internal = 3 }(unknown="grant",reader="validate")

struct DeviceMemory {
 1: required i32 device(range="0..")
 2: required i64 used(range="0..")
 3: optional i64 free(range="0..",omit="absent")
 4: optional i64 cache(range="0..",omit="absent")
}(unknown_fields="grant",doc="Memory on one device by its index in the engine's order: bytes the engine holds, bytes still free, and bytes of the engine's caches within used. The resource ledger reads it (KIT-P5).")

struct Setting {
 1: required string key(length="1..64")
 2: optional i64 integer(omit="absent")
 3: optional string text(length="..4096",omit="absent")
 4: optional bool flag(omit="absent")
}(unknown_fields="grant",doc="One engine setting as typed data: an option of the manifest's profile or one of the model's engine settings. Exactly one of integer, text and flag is present.")

struct Load {
 1: required string model(length="1..128")
 2: optional list<Setting> settings(length="..128",omit="zero")
}(unknown_fields="grant",doc="Load a model into the running engine. model is the name later calls use for it; settings configure the load.")

struct Loaded {
 1: required list<DeviceMemory> resident(length="..64")
 2: required i64 load_ms(range="0..")
}(unknown_fields="grant",doc="A model is loaded: the memory it holds on each device and the milliseconds the load took.")

struct LoadAdapter {
 1: required string model(length="1..128")
 2: required string adapter(length="1..128")
}(unknown_fields="grant",doc="Load an adapter, such as a LoRA, for a loaded model without reloading its weights. adapter is the name requests use.")

struct AdapterLoaded {
 1: required i64 load_ms(range="0..")
}(unknown_fields="grant",doc="An adapter is loaded and requests may name it.")

struct MemoryUse {
 1: required list<DeviceMemory> devices(length="..64")
}(unknown_fields="grant",doc="The engine's memory on every device.")

struct Done {
 1: required DoneReason reason
 2: optional string detail(length="..512",omit="zero")
}(unknown_fields="grant",doc="The end the SDK reports for a call without a result of its own, and for a cancelled, refused or failed call of any type. detail is one display-grade sentence.")

struct Fault {
 1: required FaultKind kind
 2: optional i32 device(range="0..",omit="absent")
 3: optional string detail(length="..512",omit="zero")
}(unknown_fields="grant",doc="A failure beneath every request, such as a lost device (KIT-P4). Every running request still ends with its own Done.")

// FrameKind is what one frame of the engine channel carries (ruling 8;
// KIT-EI5). A record stream's chunk carries one record. The launcher writes call, chunk, end and cancel; the engine's SDK
// writes ready, chunk, event, reply and fault.
enum FrameKind { ready = 1, call = 2, chunk = 3, end = 4, cancel = 5, event = 6, reply = 7, fault = 8, credit = 9 }(unknown="refuse",reader="act")

struct Arg {
 1: required i32 param(range="1..32767")
 2: required binary value(length="..1044480")
}(unknown_fields="refuse",doc="One parameter value of a call by its id in the method: a record's compact encoding, a string's UTF-8 bytes, an integer or bool in decimal, one mapped view's bytes (a list of views is one Arg per view, in order), or a lent loan's document handle in the engine, in decimal.")

// ServiceReadiness is facade endpoint@1's readiness of one service.
enum ServiceReadiness { ready = 1, not_ready = 2, unknown = 3 }(unknown="grant",reader="validate")

struct ServiceState {
 1: required ServiceName contract
 2: required ServiceReadiness readiness
 3: optional string why(length="..512",omit="zero")
}(unknown_fields="grant",doc="One service the engine serves, in facade endpoint@1's ServiceState words (FAC-B1): contract is its wire name, readiness is ready unless the engine says otherwise, and why names the reason when it is not ready. The launcher reads these fields; guarantees and capabilities stay with the provider's own Describe.")

struct Frame {
 1: required FrameKind kind
 2: required i64 request(range="0..")
 3: optional ServiceName service(omit="zero")
 4: optional string method(length="1..64",omit="zero")
 5: optional list<Arg> args(length="..128",omit="zero")
 6: optional i32 param(range="1..32767",omit="absent")
 7: optional binary bytes(length="..1044480",omit="zero")
 8: optional Done done(omit="absent")
 9: optional Fault fault(omit="absent")
 10: optional list<ServiceState> services(length="..64",omit="zero")
}(unknown_fields="refuse",doc="One frame body of the engine channel. request names the call, 1 and up, chosen by the launcher; ready and fault use 0. ready lists a ServiceState for each service the engine serves. call names the service, method and args. chunk carries bytes of the stream param: the launcher's for an input stream, ending with end for that param, and one flush of the engine's output stream. event carries one events record's encoding. reply ends a call: bytes is the result record's encoding, or done says how a call without a result of its own ended or why any call did not finish. fault carries a failure beneath every request. credit, from the engine, says its handler took the oldest unacknowledged chunk of input stream param of call request; the launcher's credit with request 0 turns credits on (KIT-EI6).")

service Base {
 Loaded load(1: Load request, 2: lend2.Loan model(view="loan"))(doc="Load a model at runtime, with the process warm. model's parts are read-only views of the regions OA holds, in the order the engine loads them (KIT-MB4); the engine maps or imports each in place.")
 void unload(1: string model(length="1..128"))(doc="Free a loaded model and end its loan; the process stays warm for the next load.")
 AdapterLoaded load_adapter(1: LoadAdapter request, 2: lend2.Loan adapter(view="loan"))(doc="Load an adapter without reloading the model's weights; adapter's parts are read-only views.")
 void unload_adapter(1: string model(length="1..128"), 2: string adapter(length="1..128"))(doc="Free an adapter and end its loan.")
 MemoryUse memory()(doc="The engine's memory on every device.")
}(wire_name="abstraction.provider/engine@1",doc="The handlers every engine serves beside its type's: load and unload at runtime, adapters, and memory. Cancel reaches a running handler as the language's own cancellation.")
