// A chat engine on OA's engine SDK for the launcher's record stream test.
// generate writes generated calls on its tool_calls stream as the request's
// model names: "count" writes max_tokens calls and returns, "forever" writes
// until the stream answers false, "fail" writes three calls and throws,
// "large" writes a call past one frame, and "old" writes none and lists two
// calls in Generated, as an engine package from before the stream does.
#define OA_MODEL_BYTES_IMPLEMENTATION
#include <abstraction/provider/engine/base/rec.h>
#include <abstraction/inference/engine/rec.h>

namespace base = abstraction::provider::engine::base;
namespace chat = abstraction::inference::engine;
namespace oa = abstraction::engine;

struct Engine : base::Base, chat::ChatEngine {
    base::Loaded load(const base::Load&, const oa::Model&, const oa::Cancellation&) override { return {}; }
    void unload(const std::string&, const oa::Cancellation&) override {}
    base::AdapterLoaded load_adapter(const base::LoadAdapter&, const oa::Model&, const oa::Cancellation&) override { return {}; }
    void unload_adapter(const std::string&, const std::string&, const oa::Cancellation&) override {}
    base::MemoryUse memory(const oa::Cancellation&) override { return {}; }

    static chat::ToolCall call(std::int64_t i) {
        chat::ToolCall c;
        c.id = "call-" + std::to_string(i);
        c.name = "tool";
        c.arguments = "{\"n\":" + std::to_string(i) + "}";
        return c;
    }

    chat::Generated generate(const chat::Generate& request, oa::Records<chat::Message>&, std::istream&, const std::vector<oa::View>&,
                             std::ostream&, std::ostream&, std::ostream&, oa::Records<chat::ToolCall>&, oa::RecordWriter<chat::ToolCall>& tool_calls,
                             const std::function<void(const chat::TokenIds&)>&, const oa::Cancellation& cancellation) override {
        chat::Generated g;
        g.finish = chat::Finish::ToolCalls;
        if (request.model == "count") {
            for (std::int64_t i = 1; i <= request.max_tokens; ++i) {
                if (!tool_calls.write(call(i))) break;
            }
        } else if (request.model == "forever") {
            for (std::int64_t i = 1; tool_calls.write(call(i)); ++i) {
            }
            if (!cancellation.cancelled()) throw std::runtime_error("the stream ended without a cancellation");
        } else if (request.model == "fail") {
            for (std::int64_t i = 1; i <= 3; ++i) tool_calls.write(call(i));
            throw std::runtime_error("the model broke");
        } else if (request.model == "large") {
            chat::ToolCall c = call(1);
            c.arguments.assign(2u << 20, 'x');
            tool_calls.write(c);
        } else if (request.model == "old") {
            g.tool_calls.push_back(call(1));
            g.tool_calls.push_back(call(2));
        }
        return g;
    }
    void save_cache(const chat::CacheKey&, std::ostream&, const oa::Cancellation&) override {}
    void restore_cache(const chat::CacheKey&, oa::View, const oa::Cancellation&) override {}
};

int main() {
    Engine engine;
    return base::serve(engine);
}
