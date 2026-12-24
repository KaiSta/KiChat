package runtime

import (
	"encoding/binary"
	"math"
	"os"
	"path/filepath"
	"testing"
)

// ggufBuilder writes the header of a GGUF the way llama.cpp's converter does: magic,
// version, two counts, then the key/value pairs. Only the parts this package reads are
// modelled; the tensor table is left out, which is also what makes these files small.
type ggufBuilder struct{ b []byte }

func (g *ggufBuilder) u32(v uint32)  { g.b = binary.LittleEndian.AppendUint32(g.b, v) }
func (g *ggufBuilder) i32(v int32)   { g.u32(uint32(v)) }
func (g *ggufBuilder) f32(v float32) { g.u32(math.Float32bits(v)) }
func (g *ggufBuilder) u64(v uint64)  { g.b = binary.LittleEndian.AppendUint64(g.b, v) }
func (g *ggufBuilder) text(s string) {
	g.u64(uint64(len(s)))
	g.b = append(g.b, s...)
}
func (g *ggufBuilder) key(k string, typ uint32) {
	g.text(k)
	g.u32(typ)
}

// ggufHeader assembles a file: a version, no tensors, and the given key/value pairs.
func ggufHeader(version uint32, kvs ...func(*ggufBuilder)) []byte {
	return ggufTensors(version, nil, kvs...)
}

// ggufTensors is the same file with a tensor table behind the key/value pairs. One
// dimension and one element each is enough: the MTP probe reads the names there and
// skips everything after them.
func ggufTensors(version uint32, tensors []string, kvs ...func(*ggufBuilder)) []byte {
	g := &ggufBuilder{b: []byte("GGUF")}
	g.u32(version)
	g.u64(uint64(len(tensors)))
	g.u64(uint64(len(kvs)))
	for _, kv := range kvs {
		kv(g)
	}
	for i, name := range tensors {
		g.text(name)
		g.u32(1)              // one dimension
		g.u64(16)             // of sixteen elements
		g.u32(0)              // f32
		g.u64(uint64(i) * 64) // data offset
	}
	return g.b
}

// ggufQuantized is a file whose tensor table carries the given quantisation types, one
// tensor per entry. The names are ordinary weights: what the probe reads here is the
// type, which is where a ternary file says it is one.
func ggufQuantized(version uint32, quants []uint32, kvs ...func(*ggufBuilder)) []byte {
	g := &ggufBuilder{b: []byte("GGUF")}
	g.u32(version)
	g.u64(uint64(len(quants)))
	g.u64(uint64(len(kvs)))
	for _, kv := range kvs {
		kv(g)
	}
	names := []string{"token_embd.weight", "blk.0.attn_q.weight", "blk.0.ffn_down.weight"}
	for i, quant := range quants {
		g.text(names[i%len(names)])
		g.u32(1)              // one dimension
		g.u64(16)             // of sixteen elements
		g.u32(quant)          // the quantisation type
		g.u64(uint64(i) * 64) // data offset
	}
	return g.b
}

// A ternary file is recognised from its tensor table: the fork's PQ2_0 (142) and PTQ1_0
// (143) are the types mainline llama.cpp refuses, so a start has to pick PrismML's build
// before it ever reaches the loader. A probe that read only the tensor names — which is
// what it did while the type bytes were skipped — could not tell the two apart.
func TestGGUFProbeFindsATernaryFile(t *testing.T) {
	cases := []struct {
		name   string
		quants []uint32
		want   bool
	}{
		{"pq2_0", []uint32{0, ggmlTypePQ2_0, 0}, true},
		{"ptq1_0", []uint32{ggmlTypePTQ1_0}, true},
		{"ordinary quants", []uint32{0, 1, 2}, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			info, err := parseGGUFInfo(ggufQuantized(3, tc.quants,
				kvString("general.architecture", "qwen3"),
				kvU32("qwen3.block_count", 2)))
			if err != nil {
				t.Fatalf("parse: %v", err)
			}
			if info.Ternary != tc.want {
				t.Errorf("Ternary = %v, want %v", info.Ternary, tc.want)
			}
		})
	}
}

func kvString(k, v string) func(*ggufBuilder) {
	return func(g *ggufBuilder) { g.key(k, 8); g.text(v) }
}
func kvU32(k string, v uint32) func(*ggufBuilder) {
	return func(g *ggufBuilder) { g.key(k, 4); g.u32(v) }
}
func kvI32(k string, v int32) func(*ggufBuilder) {
	return func(g *ggufBuilder) { g.key(k, 5); g.i32(v) }
}

// A mixture-of-experts header, with the tokenizer array after the keys it needs: the
// parse stops at the last key and must never walk that array.
func TestGGUFProbeReadsTheExpertLayout(t *testing.T) {
	data := ggufHeader(3,
		kvString("general.architecture", "qwen3moe"),
		kvString("general.name", "Qwen3.6-35B-A3B"),
		kvU32("qwen3moe.block_count", 48),
		kvU32("qwen3moe.expert_count", 256),
		kvU32("qwen3moe.expert_used_count", 8),
		func(g *ggufBuilder) {
			g.key("tokenizer.ggml.tokens", 9)
			g.u32(8)
			g.u64(3)
			g.text("a")
			g.text("b")
			g.text("c")
		},
	)
	info, err := parseGGUFInfo(data)
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if info.Architecture != "qwen3moe" || info.BlockCount != 48 || info.ExpertCount != 256 || info.ExpertUsedCount != 8 {
		t.Errorf("info = %+v, want qwen3moe/48/256/8", info)
	}
	if !info.MoE() {
		t.Error("a header with 256 experts reports dense")
	}
}

// A dense model publishes no expert keys at all, which is the answer the panel uses to
// hide the row — 0 means "read, and there are none".
func TestGGUFProbeTellsADenseModelFromAMixture(t *testing.T) {
	info, err := parseGGUFInfo(ggufHeader(3,
		kvString("general.architecture", "llama"),
		kvU32("llama.block_count", 32),
		kf32("llama.rope.freq_base", 10000),
		kvString("tokenizer.ggml.model", "gpt2"),
	))
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if info.Architecture != "llama" || info.BlockCount != 32 {
		t.Errorf("info = %+v, want llama/32", info)
	}
	if info.ExpertCount != 0 || info.MoE() {
		t.Errorf("a dense header reports %d experts", info.ExpertCount)
	}
}

func kf32(k string, v float32) func(*ggufBuilder) {
	return func(g *ggufBuilder) { g.key(k, 6); g.f32(v) }
}

// Some converters write the counts as int32 rather than uint32, and the architecture
// key is not guaranteed to come first. Both have to read the same.
func TestGGUFProbeDoesNotDependOnKeyOrderOrIntegerWidth(t *testing.T) {
	info, err := parseGGUFInfo(ggufHeader(3,
		kvI32("qwen3moe.block_count", 40),
		kvI32("qwen3moe.expert_count", 128),
		kvI32("qwen3moe.expert_used_count", 8),
		kvString("general.architecture", "qwen3moe"),
	))
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if info.Architecture != "qwen3moe" || info.BlockCount != 40 || info.ExpertCount != 128 || info.ExpertUsedCount != 8 {
		t.Errorf("info = %+v, want qwen3moe/40/128/8", info)
	}
}

// An architecture this app has never heard of still answers the layer question, because
// the keys are namespaced by whatever the file says.
func TestGGUFProbeReadsAnUnknownArchitecture(t *testing.T) {
	info, err := parseGGUFInfo(ggufHeader(3,
		kvString("general.architecture", "futuremoe"),
		kvU32("futuremoe.block_count", 61),
		kvU32("futuremoe.expert_count", 64),
	))
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if info.Architecture != "futuremoe" || info.BlockCount != 61 || info.ExpertCount != 64 {
		t.Errorf("info = %+v, want futuremoe/61/64", info)
	}
}

func TestGGUFProbeRefusesWhatItCannotRead(t *testing.T) {
	full := ggufHeader(3,
		kvString("general.architecture", "llama"),
		kvU32("llama.block_count", 32),
	)
	if _, err := parseGGUFInfo([]byte("NOPE")); err == nil {
		t.Error("a file that does not start with GGUF was read")
	}
	if _, err := parseGGUFInfo(full[:len(full)-3]); err == nil {
		t.Error("a truncated header was read as a complete one")
	}
	if _, err := parseGGUFInfo(ggufHeader(1, kvU32("llama.block_count", 32))); err == nil {
		t.Error("a version-1 header was read")
	}
	// A corrupt key count must be refused rather than walked.
	g := &ggufBuilder{b: []byte("GGUF")}
	g.u32(3)
	g.u64(0)
	g.u64(maxGGUFKeys + 1)
	if _, err := parseGGUFInfo(g.b); err == nil {
		t.Error("an absurd key count was accepted")
	}
}

// The file path is what the panel calls, and a replaced file must not keep answering
// with the previous probe: a re-quantised model has a different size.
func TestGGUFProbeReadsTheFileAndDropsAStaleEntry(t *testing.T) {
	forgetGgufProbes()
	path := filepath.Join(t.TempDir(), "model.gguf")
	if err := os.WriteFile(path, ggufHeader(3,
		kvString("general.architecture", "qwen3moe"),
		kvU32("qwen3moe.block_count", 48),
		kvU32("qwen3moe.expert_count", 256),
	), 0o644); err != nil {
		t.Fatal(err)
	}
	info, err := ProbeGGUF(path)
	if err != nil {
		t.Fatalf("probe: %v", err)
	}
	if info.ExpertCount != 256 {
		t.Errorf("ExpertCount = %d, want 256", info.ExpertCount)
	}

	// A different file at the same path, one byte longer, must be read again.
	replaced := append(ggufHeader(3,
		kvString("general.architecture", "llama"),
		kvU32("llama.block_count", 32),
	), 0)
	if err := os.WriteFile(path, replaced, 0o644); err != nil {
		t.Fatal(err)
	}
	info, err = ProbeGGUF(path)
	if err != nil {
		t.Fatalf("probe after replace: %v", err)
	}
	if info.Architecture != "llama" || info.ExpertCount != 0 {
		t.Errorf("a replaced file still answered %+v", info)
	}
}

// Every tensor-table entry gets a real data offset and data section so the probe can
// take each tensor's size from the next offset (and the end of the data section).
type ggufTestTensor struct {
	name   string
	offset uint64
}

func ggufTensorTable(version uint32, tensors []ggufTestTensor, dataBytes int, kvs ...func(*ggufBuilder)) []byte {
	g := &ggufBuilder{b: []byte("GGUF")}
	g.u32(version)
	g.u64(uint64(len(tensors)))
	g.u64(uint64(len(kvs)))
	for _, kv := range kvs {
		kv(g)
	}
	for _, tensor := range tensors {
		g.text(tensor.name)
		g.u32(1)
		g.u64(16)
		g.u32(0)
		g.u64(tensor.offset)
	}
	g.b = append(g.b, make([]byte, dataBytes)...)
	return g.b
}

// The expert share comes from the tensor table, not from file names. The routed expert
// matrices count; the shared expert and the engram table do not.
func TestGGUFProbeMeasuresTheExpertShare(t *testing.T) {
	data := ggufTensorTable(3, []ggufTestTensor{
		{"blk.0.attn_q.weight", 0},           // 100 bytes
		{"blk.0.ffn_down_exps.weight", 100},  // 200
		{"blk.0.ffn_up_exps.weight", 300},    // 300
		{"blk.0.ffn_down_shexp.weight", 600}, // 100, shared expert stays on the card
		{"per_layer_token_embd.weight", 700}, // 300, excluded from weight bytes
	}, 1000,
		kvString("general.architecture", "qwen3moe"),
		kvU32("qwen3moe.block_count", 1),
		kvU32("qwen3moe.expert_count", 8),
	)
	info, err := parseGGUFInfo(data)
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if info.ExpertBytes != 500 || info.WeightBytes != 700 {
		t.Errorf("expert/weight bytes = %d/%d, want 500/700", info.ExpertBytes, info.WeightBytes)
	}
	if got, want := info.ExpertShare(), 500.0/700.0; math.Abs(got-want) > 1e-9 {
		t.Errorf("ExpertShare = %v, want %v", got, want)
	}
}

// The suggestion is a starting point. It moves only routed-expert weights, and the room
// they have to fit into is the free memory less the fit margin and the KV reserve.
func TestSuggestExpertLayers(t *testing.T) {
	const gb = int64(1) << 30
	cases := []struct {
		name       string
		blockCount int
		model      int64
		experts    int64
		free       int64
		margin     int64
		kv         int64
		want       int
	}{
		{"fits with margin and KV", 48, 9 * gb, 8 * gb, 12 * gb, 1 * gb, 2 * gb, 0},
		{"20 GiB model with 16 GiB experts on a 12 GiB card", 48, 20 * gb, 16 * gb, 12 * gb, 1 * gb, 2 * gb, 33},
		{"over by 1 GiB of experts", 48, 10 * gb, 8 * gb, 12 * gb, 1 * gb, 2 * gb, 6},
		{"just over: at least one layer", 48, 9*gb + 1, 8 * gb, 12 * gb, 1 * gb, 2 * gb, 1},
		{"all experts still not enough", 48, 30 * gb, 8 * gb, 12 * gb, 1 * gb, 2 * gb, 48},
		{"margin and KV exceed free memory", 48, 20 * gb, 16 * gb, 1 * gb, 1 * gb, 2 * gb, 48},
		{"usable equals the model", 48, 10 * gb, 8 * gb, 13 * gb, 1 * gb, 2 * gb, 0},
		{"exact division rounds to the exact layer count", 48, 100, 48, 93, 0, 0, 7},
		{"no card reported", 48, 20 * gb, 16 * gb, 0, 1 * gb, 2 * gb, 0},
		{"no header", 0, 20 * gb, 16 * gb, 12 * gb, 1 * gb, 2 * gb, 0},
		{"no expert share", 48, 20 * gb, 0, 12 * gb, 1 * gb, 2 * gb, 0},
		{"never more than the model has", 4, 100 * gb, 10 * gb, 1 * gb, 0, 0, 4},
	}
	for _, tc := range cases {
		if got := SuggestExpertLayers(tc.blockCount, tc.model, tc.experts, tc.free, tc.margin, tc.kv); got != tc.want {
			t.Errorf("%s: SuggestExpertLayers(%d, %d, %d, %d, %d, %d) = %d, want %d",
				tc.name, tc.blockCount, tc.model, tc.experts, tc.free, tc.margin, tc.kv, got, tc.want)
		}
	}
}

// A dense model is never told to move experts. The arithmetic above is about layers, and
// an oversized dense file satisfies it, so the header has to be the thing that says no:
// both the panel's prefill and the chat's picker otherwise turn the number into
// `--n-cpu-moe` on a model whose expert count is zero. A mixture whose tensor table did
// not give a share also gets no number rather than one made from the whole file.
func TestDenseModelGetsNoExpertSuggestion(t *testing.T) {
	const gb = int64(1) << 30
	dense := GGUFInfo{Architecture: "llama", BlockCount: 32}
	if got := SuggestForModel(dense, 20*gb, 4*gb, 1*gb, 2*gb); got != 0 {
		t.Errorf("a dense model that does not fit got %d layers, want no suggestion", got)
	}
	// The same arithmetic on a mixture answers, so the zero above is the expert count
	// talking rather than a share that came out empty.
	moe := GGUFInfo{Architecture: "qwen3moe", BlockCount: 48, ExpertCount: 256, ExpertUsedCount: 8, ExpertBytes: 16 * gb, WeightBytes: 20 * gb}
	if got := SuggestForModel(moe, 20*gb, 4*gb, 1*gb, 2*gb); got == 0 {
		t.Error("a mixture that does not fit got no suggestion at all")
	}
	unknown := GGUFInfo{Architecture: "qwen3moe", BlockCount: 48, ExpertCount: 256, ExpertUsedCount: 8}
	if got := SuggestForModel(unknown, 20*gb, 4*gb, 1*gb, 2*gb); got != 0 {
		t.Errorf("a mixture without measured expert bytes got %d layers, want no suggestion", got)
	}
}

// A conversion can keep the head tensors and drop the count llama.cpp splits the block
// table by. The probe reads the tensor names for that case, and the count it finds is
// the one a start hands back as `--override-kv`.
func TestGGUFProbeFindsMTPHeadsTheMetadataDoesNotDeclare(t *testing.T) {
	info, err := parseGGUFInfo(ggufTensors(3, []string{
		"token_embd.weight",
		"blk.0.attn_norm.weight",
		"blk.63.ffn_down.weight",
		"blk.64.attn_norm.weight",
		"blk.64.nextn.eh_proj.weight",
		"blk.64.nextn.enorm.weight",
		"blk.64.nextn.hnorm.weight",
		"blk.64.nextn.shared_head_norm.weight",
		"output.weight",
	},
		kvString("general.architecture", "qwen35"),
		kvU32("qwen35.block_count", 65),
	))
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if info.MTPLayers != 1 || !info.MTPFromTensors || !info.MTP() {
		t.Errorf("MTP = %d from tensors = %v, want the one head the tensors declare",
			info.MTPLayers, info.MTPFromTensors)
	}
	if got := info.MTPKVOverride(); got != "qwen35.nextn_predict_layers=int:1" {
		t.Errorf("override = %q, want qwen35.nextn_predict_layers=int:1", got)
	}
}

// The count is taken from the tensors only when it is unambiguous: one head, in the
// block after the trunk. Anything else is left alone, because the override would make
// llama.cpp reinterpret trunk layers as a head.
func TestGGUFProbeLeavesAnAmbiguousTensorLayoutAlone(t *testing.T) {
	cases := []struct {
		name    string
		tensors []string
	}{
		{"a head that is not the last block", []string{"blk.0.nextn.eh_proj.weight"}},
		{"two heads", []string{"blk.63.nextn.eh_proj.weight", "blk.64.nextn.eh_proj.weight"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			info, err := parseGGUFInfo(ggufTensors(3, tc.tensors,
				kvString("general.architecture", "qwen35"),
				kvU32("qwen35.block_count", 65),
			))
			if err != nil {
				t.Fatalf("parse: %v", err)
			}
			if info.MTPLayers != 0 || info.MTPFromTensors {
				t.Errorf("MTP = %d from tensors = %v, want no guess", info.MTPLayers, info.MTPFromTensors)
			}
			if got := info.MTPKVOverride(); got != "" {
				t.Errorf("override = %q, want none", got)
			}
		})
	}
}

// A file that declares the count in its metadata needs no override: that is the key
// llama.cpp already reads, so a pair saying the same thing would only be noise.
func TestGGUFProbeDeclaredCountNeedsNoOverride(t *testing.T) {
	info, err := parseGGUFInfo(ggufTensors(3, []string{"blk.64.nextn.eh_proj.weight"},
		kvString("general.architecture", "qwen35"),
		kvU32("qwen35.block_count", 65),
		kvU32("qwen35.nextn_predict_layers", 1),
	))
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if !info.MTP() || info.MTPFromTensors {
		t.Errorf("MTP = %d from tensors = %v, want the declared count", info.MTPLayers, info.MTPFromTensors)
	}
	if got := info.MTPKVOverride(); got != "" {
		t.Errorf("override = %q, want none", got)
	}
}

// A download that is still running has its architecture and expert counts long before
// its tail, and a file the app cannot finish reading must not answer "nothing known":
// the panel would lose the expert row it had a moment earlier. The strict parse has to
// report the truncation so the bigger window is tried, and the tolerant one keeps what
// it read.
func TestGGUFProbeKeepsWhatItReadOfADamagedTail(t *testing.T) {
	data := ggufTensors(3, []string{"blk.0.attn_norm.weight"},
		kvString("general.architecture", "qwen35"),
		kvU32("qwen35.block_count", 65),
		kvU32("qwen35.expert_count", 8),
	)
	path := filepath.Join(t.TempDir(), "partial.gguf")
	// The tensor entry is cut in half: the name and the header behind it, and none of the
	// dimensions that close it.
	if err := os.WriteFile(path, data[:len(data)-40], 0o644); err != nil {
		t.Fatal(err)
	}
	forgetGgufProbes()
	info, err := ProbeGGUF(path)
	if err != nil {
		t.Fatalf("probe: %v", err)
	}
	if info.Architecture != "qwen35" || info.BlockCount != 65 || info.ExpertCount != 8 {
		t.Errorf("a damaged tail lost the header: %+v", info)
	}
	if info.MTP() {
		t.Errorf("a half-read tensor table claimed %d MTP heads", info.MTPLayers)
	}
}

// The shape that got this wrong: a real conversion writes the tokenizer arrays first and
// the architecture scalars after them. Measured on ISTA-DASLab's
// Qwen3.8-27B-GSQ-RCO-IQ3_S-mtp.gguf, `tokenizer.ggml.tokens` sits at byte 1868 and
// `qwen35.nextn_predict_layers` at 10 944 502 — a read that stopped at the first
// tokenizer key never saw the head count, so the panel said "no MTP" about a file that
// declares it while llama.cpp, which reads the whole table, loaded the heads.
func TestGGUFProbeReadsTheMTPCountWrittenAfterTheTokenizerArrays(t *testing.T) {
	info, err := parseGGUFInfo(ggufHeader(3,
		kvString("general.architecture", "qwen35"),
		kvU32("qwen35.block_count", 65),
		func(g *ggufBuilder) {
			g.key("tokenizer.ggml.tokens", 9)
			g.u32(8)
			g.u64(3)
			g.text("a")
			g.text("b")
			g.text("c")
		},
		kvU32("qwen35.nextn_predict_layers", 1),
	))
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if info.MTPLayers != 1 || !info.MTP() {
		t.Errorf("MTP layers = %d, want the one the header declares", info.MTPLayers)
	}
	// Declared metadata needs no help from the tensor table, and no override.
	if info.MTPFromTensors || info.MTPKVOverride() != "" {
		t.Errorf("a declared count came from the tensors: %+v", info)
	}
}

// Multi-token prediction is declared by the converter in one metadata value, and only a
// file that carries the heads can be started with the flag: llama.cpp rejects it on a
// model without them, so the suggestion and the start both ask this question first.
func TestGGUFProbeFindsTheMTPHeads(t *testing.T) {
	data := ggufHeader(3,
		kvString("general.architecture", "qwen35moe"),
		kvU32("qwen35moe.block_count", 48),
		kvU32("qwen35moe.expert_count", 256),
		kvU32("qwen35moe.expert_used_count", 8),
		kvU32("qwen35moe.nextn_predict_layers", 1),
		// The tokenizer array follows, and the count must survive it: the parse walks
		// the whole key/value table to reach the tensor table, so an array between the
		// scalars and the end is what a real header puts there.
		func(g *ggufBuilder) {
			g.key("tokenizer.ggml.tokens", 9)
			g.u32(8)
			g.u64(3)
			g.text("a")
			g.text("b")
			g.text("c")
		},
	)
	path := filepath.Join(t.TempDir(), "mtp.gguf")
	if err := os.WriteFile(path, data, 0o644); err != nil {
		t.Fatal(err)
	}
	forgetGgufProbes()
	info, err := ProbeGGUF(path)
	if err != nil {
		t.Fatalf("probe: %v", err)
	}
	if info.MTPLayers != 1 || !info.MTP() {
		t.Errorf("MTP layers = %d, want the one the header declares", info.MTPLayers)
	}
	if got := SuggestMTPDraftTokens(info); got != 3 {
		t.Errorf("suggested drafts = %d, want 3", got)
	}
	if got := SuggestMTPConfidence(info); got != 0.75 {
		t.Errorf("suggested floor = %v, want 0.75", got)
	}

	// A file without the key is not told to speculate: the row does not appear and the
	// start sends no flag.
	dense := ggufHeader(3, kvString("general.architecture", "llama"), kvU32("llama.block_count", 32))
	plain := filepath.Join(t.TempDir(), "plain.gguf")
	if err := os.WriteFile(plain, dense, 0o644); err != nil {
		t.Fatal(err)
	}
	forgetGgufProbes()
	info, err = ProbeGGUF(plain)
	if err != nil {
		t.Fatalf("probe: %v", err)
	}
	if info.MTP() || SuggestMTPDraftTokens(info) != 0 || SuggestMTPConfidence(info) != 0 {
		t.Errorf("a file without MTP heads reports %d heads, %d drafts and floor %v",
			info.MTPLayers, SuggestMTPDraftTokens(info), SuggestMTPConfidence(info))
	}
}

// TestGGUFProbeSeesTheEngramTensor: Qwen4's read-from-disk table is recognised from the
// header's tensor names — the property llama.cpp keys on — so a start can keep it off the
// card, and a file of ordinary weights reports no table.
func TestGGUFProbeSeesTheEngramTensor(t *testing.T) {
	header := func(tensors ...string) []byte {
		return ggufTensors(3, tensors,
			kvString("general.architecture", "qwen3moe"),
			kvU32("qwen3moe.block_count", 48),
			// Declared, so the head count is not what sends the parse into the table:
			// the table is read for the engram tensor whether or not it is wanted.
			kvU32("qwen3moe.nextn_predict_layers", 1))
	}
	with, err := parseGGUFInfo(header("token_embd.weight", "per_layer_token_embd.weight"))
	if err != nil {
		t.Fatalf("parseGGUFInfo: %v", err)
	}
	if !with.EngramTensor {
		t.Error("the per-layer token embedding was not recognised")
	}
	plain, err := parseGGUFInfo(header("token_embd.weight"))
	if err != nil {
		t.Fatalf("parseGGUFInfo: %v", err)
	}
	if plain.EngramTensor {
		t.Error("a file without the tensor was reported as carrying one")
	}
}
