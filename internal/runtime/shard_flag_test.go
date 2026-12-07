package runtime

import "testing"

// TestAShardFromAnotherFolderIsNamed: `--shard` (an alias of `--ple`, PR #31185) is how
// llama.cpp is told where a set's engram lives when it is not beside the weights. A blank
// entry is skipped rather than sent as an empty path, which llama.cpp would try to open.
func TestAShardFromAnotherFolderIsNamed(t *testing.T) {
	const shard = "/fast/engram/Qwen4-35B-A3B-UD-Q4_K_M-00002-of-00002.gguf"
	args := Options{Model: "/m.gguf", Shards: []string{shard, "  "}}.args()

	named := false
	for i := 0; i+1 < len(args); i++ {
		if args[i] == "--shard" && args[i+1] == shard {
			named = true
		}
	}
	if !named {
		t.Errorf("args = %v, want --shard %s", args, shard)
	}
	for _, arg := range args {
		if arg == "" {
			t.Errorf("an empty argument reached the command line: %v", args)
		}
	}

	quiet := (Options{Model: "/m.gguf"}).args()
	for _, arg := range quiet {
		if arg == "--shard" {
			t.Errorf("a set with every shard beside it got the flag: %v", quiet)
		}
	}
}
