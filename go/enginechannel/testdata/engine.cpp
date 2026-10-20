// A base-only engine on OA's engine SDK for the launcher's test: memory
// reports a fault, then answers; unload fails with a control character in its
// sentence.
#define OA_MODEL_BYTES_IMPLEMENTATION
#include <abstraction/provider/engine/base/rec.h>

namespace base = abstraction::provider::engine::base;
namespace oa = abstraction::engine;

struct Engine : base::Base {
    base::Loaded load(const base::Load&, const oa::Model&, const oa::Cancellation&) override { return {}; }
    void unload(const std::string&, const oa::Cancellation&) override { throw std::runtime_error("no\x01model"); }
    base::AdapterLoaded load_adapter(const base::LoadAdapter&, const oa::Model&, const oa::Cancellation&) override { return {}; }
    void unload_adapter(const std::string&, const std::string&, const oa::Cancellation&) override {}
    base::MemoryUse memory(const oa::Cancellation&) override {
        base::Fault f;
        f.kind = base::FaultKind::DeviceLost;
        f.device = 1;
        base::report(f);
        base::MemoryUse m;
        base::DeviceMemory d;
        d.used = 42;
        m.devices.push_back(d);
        return m;
    }
};

int main() {
    Engine engine;
    return base::serve(engine);
}
