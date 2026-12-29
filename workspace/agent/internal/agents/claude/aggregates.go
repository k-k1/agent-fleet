package claude

import (
	"hash/maphash"
	"maps"
	"slices"
	"sync"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/transcript"
)

// Aggregates is what /messages needs from the whole transcript on every poll, however small the
// window it sends. The caller owns all of it.
type Aggregates struct {
	Rewound map[int]int                  // RewoundPrompts
	Answers map[string]InteractionAnswer // CollectInteractionAnswers
	Settled Settled                      // SettledAt
	Tasks   []transcript.Task            // CollectTasks
	Queued  []string                     // CollectQueued
}

// aggregateState is the folds over the first lines of one transcript. A poll repeats every second or
// so while a conversation is on screen, and parsing all of a 70 MB transcript for each took more
// than half of the Agent's CPU (#7430). A new aggregate over all lines belongs in here as a fold,
// never in a loop of its own in the handler.
type aggregateState struct {
	mu   sync.Mutex
	done int    // lines folded
	sum  uint64 // their hash

	rewound *rewoundFold
	answers *answersFold
	settled *settledFold
	tasks   *tasksFold
	queued  queuedFold

	used time.Time // guarded by aggregatesMu
}

func (a *aggregateState) reset() {
	a.done, a.sum = 0, 0
	a.rewound, a.answers, a.settled = newRewoundFold(), newAnswersFold(), newSettledFold()
	a.tasks, a.queued = newTasksFold(), queuedFold{}
}

// aggregatesKept bounds the states: one for every conversation on somebody's screen is enough, and
// one of a long conversation takes a few megabytes.
const aggregatesKept = 16

var (
	aggregatesMu   sync.Mutex
	aggregates     = map[string]*aggregateState{} // by transcript path
	aggregatesSeed = maphash.MakeSeed()
)

// aggregateFolded is told how many lines a call folded; tests count them.
var aggregateFolded = func(int) {}

// ReadAggregates folds the lines of the transcript at path. Lines it folded before are not parsed
// again: it hashes them, which is cheap beside parsing, and starts over when they are not the same
// ones (a compaction, a replaced file, or a reader that is behind another).
func ReadAggregates(path string, lines [][]byte) Aggregates {
	a := aggregateStateOf(path)
	a.mu.Lock()
	defer a.mu.Unlock()

	var h maphash.Hash
	h.SetSeed(aggregatesSeed)
	hashed := 0
	for ; hashed < len(lines) && hashed < a.done; hashed++ {
		hashLine(&h, lines[hashed])
	}
	if a.rewound == nil || hashed != a.done || h.Sum64() != a.sum {
		a.reset()
	}
	aggregateFolded(len(lines) - a.done)
	for i := a.done; i < len(lines); i++ {
		a.rewound.add(i, lines[i])
		a.answers.add(lines[i])
		a.settled.add(lines[i])
		a.tasks.add(lines[i])
		a.queued.add(lines[i])
		a.done = i + 1 // with the old sum: a fold that panics is started over by the next call
	}
	for ; hashed < len(lines); hashed++ {
		hashLine(&h, lines[hashed])
	}
	a.sum = h.Sum64()
	return Aggregates{
		Rewound: a.rewound.rewound(),
		Answers: maps.Clone(a.answers.out),
		Settled: a.settled.at,
		Tasks:   a.tasks.list(),
		Queued:  slices.Clone(a.queued.queue),
	}
}

func hashLine(h *maphash.Hash, ln []byte) {
	_, _ = h.Write(ln)
	_ = h.WriteByte('\n')
}

func aggregateStateOf(path string) *aggregateState {
	aggregatesMu.Lock()
	defer aggregatesMu.Unlock()
	a := aggregates[path]
	if a == nil {
		if len(aggregates) >= aggregatesKept {
			oldest := ""
			for p, o := range aggregates {
				if oldest == "" || o.used.Before(aggregates[oldest].used) {
					oldest = p
				}
			}
			delete(aggregates, oldest)
		}
		a = &aggregateState{}
		aggregates[path] = a
	}
	a.used = time.Now()
	return a
}
