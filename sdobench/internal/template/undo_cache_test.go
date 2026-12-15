package template

import (
	"context"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/self-defining-systems/sdo/sdobench/internal/action"
	"github.com/self-defining-systems/sdo/sdobench/internal/action/conformance"
	"github.com/self-defining-systems/sdo/sdobench/internal/k8sfault"
	"github.com/self-defining-systems/sdo/sdobench/internal/targets"
)

// cachedStore is a mongo behind a memcached with traffic running: after every
// command a read of a record that is not cached fills the cache with what the
// database holds then.
type cachedStore struct {
	statement, undo, check, effect string
	damaged                        bool
	cache                          map[string]string
}

const record = "record-1"

var mcRE = regexp.MustCompile(`\b(flush_all|set|get) ?([\w-]*)`)

func (cs *cachedStore) read() {
	if _, ok := cs.cache[record]; !ok {
		cs.cache[record] = map[bool]string{false: "clean", true: "damaged"}[cs.damaged]
	}
}

func (cs *cachedStore) handle(_ *conformance.Sim, _ []byte, name string, args []string) ([]byte, error, bool) {
	i := slices.Index(args, "--")
	if name != "kubectl" || i < 0 || !slices.Contains(args, "exec") {
		return nil, nil, false
	}
	defer cs.read()
	client := args[i+1:]
	if j := slices.Index(client, "--eval"); j >= 0 {
		switch client[j+1] {
		case cs.statement:
			cs.damaged = true
		case cs.undo:
			cs.damaged = false
		case cs.check, cs.effect: // the damage is the data change itself: both read it
			n := 0
			if cs.damaged {
				n = 1
			}
			return []byte(fmt.Sprintf("%d\n", n)), nil, true
		default:
			return nil, fmt.Errorf("unknown mongo statement %q", client[j+1]), true
		}
		return nil, nil, true
	}
	// memcached: bash -c <the mc function> <script>
	script := client[len(client)-1]
	script = script[strings.LastIndex(script, "exec 3<&-\n}\n")+len("exec 3<&-\n}\n"):]
	if script == "echo 1" {
		return []byte("1\n"), nil, true
	}
	hits := 0
	for _, m := range mcRE.FindAllStringSubmatch(script, -1) {
		switch m[1] {
		case "flush_all":
			clear(cs.cache)
		case "set":
			cs.cache[m[2]] = "marker"
		case "get":
			if _, ok := cs.cache[m[2]]; ok {
				hits++
			}
		}
	}
	return []byte(fmt.Sprintf("%d\n", hits)), nil, true
}

// Undo runs the steps last first while users keep reading. Afterwards every
// step's check reads what it read before the inject, the database is repaired
// and nothing cached from the damaged data is left.
func TestUndoOfACachedStoreDamageLeavesNothingStale(t *testing.T) {
	if err := LoadPack("../../examples/hotel-reservation", "hotel-reservation"); err != nil {
		t.Fatal(err)
	}
	for name, stores := range map[string][2]string{
		"profile-db-address-renamed-single": {"mongodb-profile", "memcached-profile"},
		"profile-db-address-renamed-wide":   {"mongodb-profile", "memcached-profile"},
		"profile-record-oversized":          {"mongodb-profile", "memcached-profile"},
		"rate-plans-missing-room-type":      {"mongodb-rate", "memcached-rate"},
	} {
		t.Run(name, func(t *testing.T) {
			en, ok := Get(name)
			if !ok {
				t.Fatal("no such entry")
			}
			db := "deploy/" + stores[0]
			in, err := New(en, targets.Target{ID: "dependency:" + db + ":27017", Kind: "dependency", Attrs: map[string]any{"workload": db, "kind": "mongo"}}, nil, nil)
			if err != nil {
				t.Fatal(err)
			}
			res, err := in.Resolve("ns")
			if err != nil {
				t.Fatal(err)
			}
			cs := &cachedStore{cache: map[string]string{}}
			for _, st := range res.Steps {
				if st.Args.Str("protocol") == targets.ProtoMongo {
					cs.statement, cs.undo, cs.check, cs.effect = st.Args.Str("statement"), st.Args.Str("undo"), st.Args.Str("check"), st.Args.Str("effect")
				}
			}
			sim := conformance.NewSim("ns")
			for i, s := range stores {
				sim.AddWorkload("deploy/"+s, map[string]string{"app": s})
				sim.AddPod(conformance.Pod{Name: s + "-0", Labels: map[string]string{"app": s}, PID: 3 + i})
			}
			sim.Handlers = append(sim.Handlers, cs.handle)
			e := takeEnv(sim)
			e.StateDir = t.TempDir()
			ctx := context.Background()
			checks := func() (out []bool) {
				for i, st := range res.Steps {
					on, err := st.Action.Active(ctx, e, action.Call{Args: st.Args, State: k8sfault.StatePath(e, "test", fmt.Sprint(i))})
					if err != nil {
						t.Fatal(err)
					}
					out = append(out, on)
				}
				return out
			}
			cs.read()
			before := checks()
			r, err := AsFault(in, action.App{})
			if err != nil {
				t.Fatal(err)
			}
			if err := r.Inject(ctx, e); err != nil {
				t.Fatal(err)
			}
			if on, err := r.Active(ctx, e); err != nil || !on || cs.cache[record] != "damaged" {
				t.Fatalf("the fault did not take: active %v, %v, cache %v", on, err, cs.cache)
			}
			if err := r.Undo(ctx, e); err != nil {
				t.Fatal(err)
			}
			if after := checks(); !slices.Equal(before, after) {
				t.Errorf("step checks before the inject %v, after the undo %v", before, after)
			}
			if cs.damaged || cs.cache[record] != "clean" {
				t.Errorf("after the undo: database damaged %v, cache %v", cs.damaged, cs.cache)
			}
		})
	}
}
