#!/usr/bin/env bash
# diagram-smoke.sh — render the container and component presets of one or
# more Chronicle projects and fail when a view is unreadable.
#
#   scripts/diagram-smoke.sh [--max-unconfirmed R|c1=R,c2=R,...] <project-dir>...
#       each project has .depbot/chronicle.db; R is a share, default 0.20;
#       a bare number applies to every preset, name=R pairs set single presets
#       (a preset not named keeps 0.20)
#
# For every project and preset (c1 c2 c3 api services) it prints one line
# (cards, arrows, hidden, signals, quality) and exits 1 when:
#   - a view draws more cards than its budget (the engine's own PresetBudget),
#   - more than 2x budget arrows are drawn,
#   - more than R of the graph edges the view covers are unconfirmed
#     (token match, asserted or rejected, never structural), counted BEFORE
#     folding and budget so hiding a doubtful fact cannot clean a diagram,
#   - the view engine fails.
# signals / arrow_signals are printed as display facts and gate nothing.
# The review of 2026-11-05 found C2 of a real repository drawing 526 cards and
# every card lit with "confidence 60%"; this is the gate against that.
set -u
CHRONICLE=${CHRONICLE:-chronicle}
PRESETS=${PRESETS:-"c1 c2 c3 api services"}
MAXU=0.20
if [ "${1:-}" = "--max-unconfirmed" ]; then MAXU=$2; shift 2; fi
export MAXU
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
import os
q=d["quality"]; limits=os.environ["MAXU"]
if "=" in limits:
    per=dict(kv.split("=") for kv in limits.split(","))
    maxu=float(per.get(d["preset"],"0.20"))
else:
    maxu=float(limits)
preset=d["preset"]; frames=d["frames"]; cards=d["cards"]; free=d["free"]; arrows=d["arrows"]; hidden=d["hidden"]; budget=d["budget"]; signals=d["signals"]
unconf=q["token_match"]+q["asserted"]+q["rejected"]
den=q["structural"]+unconf
share=(unconf/den) if den else 0.0
bad=[]
if cards>budget: bad.append("over budget (%d>%d)" % (cards, budget))
if arrows>2*budget: bad.append("too many arrows (%d>%d)" % (arrows, 2*budget))
if share>maxu: bad.append("unconfirmed facts %d%% > %d%%" % (round(share*100), round(maxu*100)))
tail=("  <-- " + "; ".join(bad)) if bad else ""
print("%-9s frames=%3d cards=%3d free=%3d arrows=%4d hidden=%5d signals=%3d arrow_signals=%3d facts=%3d unconfirmed=%3d share=%.2f%s" % (preset, frames, cards, free, arrows, hidden, signals, d["arrow_signals"], q["edges"], unconf, share, tail))
sys.exit(1 if bad else 0)') || fail=1
    echo "$dir $line"
  done
done
exit $fail
