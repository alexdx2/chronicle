#!/usr/bin/env bash
# diagram-smoke.sh — render the container and component presets of one or
# more Chronicle projects and fail when a view is unreadable.
#
#   scripts/diagram-smoke.sh <project-dir>...      # each has .depbot/chronicle.db
#
# For every project and preset (c1 c2 c3 api services) it prints one line
# (cards, arrows, hidden, signals, notes) and exits 1 when:
#   - a view draws more cards than its budget (the engine's own PresetBudget),
#   - more than 20% of the drawn cards carry a provenance signal line,
#   - the view engine fails.
# The review of 2026-11-05 found C2 of a real repository drawing 526 cards and
# every card lit with "confidence 60%"; this is the gate against that.
set -u
CHRONICLE=${CHRONICLE:-chronicle}
PRESETS=${PRESETS:-"c1 c2 c3 api services"}
fail=0
for dir in "$@"; do
  if [ ! -f "$dir/.depbot/chronicle.db" ]; then
    echo "SKIP $dir: no .depbot/chronicle.db"; continue
  fi
  for p in $PRESETS; do
    out=$("$CHRONICLE" --project "$dir" view render --preset "$p" --format summary 2>&1) || { echo "FAIL $dir $p: $out"; fail=1; continue; }
    line=$(printf '%s' "$out" | python3 -c '
import json,sys
d=json.load(sys.stdin)
preset=d["preset"]; frames=d["frames"]; cards=d["cards"]; free=d["free"]; arrows=d["arrows"]; hidden=d["hidden"]; budget=d["budget"]; signals=d["signals"]
ratio=(signals/cards) if cards else 0.0
bad=[]
if cards>budget: bad.append("over budget (%d>%d)" % (cards, budget))
if cards and ratio>0.2: bad.append("signals on %d%% of cards" % int(ratio*100))
tail=("  <-- " + "; ".join(bad)) if bad else ""
print("%-9s frames=%3d cards=%3d free=%3d arrows=%4d hidden=%5d signals=%3d%s" % (preset, frames, cards, free, arrows, hidden, signals, tail))
sys.exit(1 if bad else 0)') || fail=1
    echo "$dir $line"
  done
done
exit $fail
