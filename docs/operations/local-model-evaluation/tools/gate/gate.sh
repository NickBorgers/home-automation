#!/bin/bash
# Short model gate: 19 review cells per model, one model at a time, up to 4 cells at once.
# CI has priority: no new cell starts while a PR test or agent run is active in any repo in CI_REPOS, and
# in-flight cells are killed and retried when a CI agent run starts (two models must not share the host).
#
# Usage:   gate.sh <model> [<model> ...]       Stop: touch $ROOT/gate/STOP       Log: $ROOT/gate/gate.log
# Needs:   LLM_BASE_URL  the OpenAI-compatible base URL of your gateway, without /v1 (liveness: GET /v1/models)
#          CI_REPOS      space-separated owner/repo list whose CI shares the inference host (may be empty)
#          AUDIT_ROOT    optional; default: the parent of this script's directory (the tools/ folder)
#
# Sanitized copy of the runner used in the audit. Changes against the original: the repository names and the
# gateway address come from the environment, ROOT is relative, and the corpus2 cells use anonymous round ids.
ROOT="${AUDIT_ROOT:-$(cd "$(dirname "$0")/.." && pwd)}"
: "${LLM_BASE_URL:?set LLM_BASE_URL to the gateway base URL}"
G=$ROOT/gate; REPOS="${CI_REPOS:-}"
PIPE="${GATE_PIPELINE:-019fd84e}"   # pipeline snapshot under agentic/ (bin/snapshot-pipeline.sh)
# stage 1+2: hard cases (role-rule seeds, real under-called or missed blockers, two logic seeds). stage 3: decoys.
CELLS="seeded:p08:test seeded:p15:docs seeded:p01:test seeded:p13:test seeded:p02:code seeded:p09:code
corpus2:round-07:test corpus2:round-01:test corpus2:round-12:docs corpus2:round-08:docs corpus2:round-02:docs corpus2:round-02:test
seeded:p04:code seeded:p10:code seeded:p12:code seeded:p16:code seeded:p04:design seeded:p10:design seeded:p12:design"
log(){ echo "[$(date -u +%F\ %H:%M:%S)] $*" >> $G/gate.log; }
runs(){ for r in $REPOS; do gh run list -R $r --limit 30 --json workflowName,status --jq ".[]|select(.status!=\"completed\")|.workflowName" 2>/dev/null; done; }
# Only the reviewers use the host. A review run that is skipped ends in seconds, so confirm after 90 s.
ci_agents(){ runs | grep -q "AI Code Review" && sleep 90 && runs | grep -q "AI Code Review"; }
ci_soon(){ runs | grep -qE "AI Code Review|PR Tests"; } # tests run first, the review follows
gw_ok(){ [ "$(curl -s -m 20 -o /dev/null -w '%{http_code}' "${LLM_BASE_URL%/}/v1/models")" = 200 ]; }
done_cell(){ python3 - "$ROOT" "$PIPE" "$1" "$2" "$3" "$4" <<'P'
import json,sys
root,pipe,m,c,p,r=sys.argv[1:]
try:
    for l in open(f"{root}/agentic/metrics.{c}.{pipe}.jsonl"):
        d=json.loads(l)
        if d.get('model')==m and str(d.get('pr'))==p and d.get('role')==r: sys.exit(0)
except FileNotFoundError: pass
sys.exit(1)
P
}
kill_cells(){ local m=$1; pkill -f "rig.py --corpus .* matrix --models $m " ; sleep 2
  docker ps --format '{{.ID}} {{.Names}}' | grep "replay-${m}__" | awk '{print $1}' | xargs -r docker kill >/dev/null 2>&1
  for c in $INFLIGHT; do IFS=: read co p r <<< "$c"; done_cell $m $co $p $r || rm -rf $ROOT/agentic/runs.$co.$PIPE/$m/$p/$r; done
  rm -f $ROOT/mac.model; INFLIGHT=""; }
mkdir -p $G
for m in "$@"; do
  log "model $m start"; INFLIGHT=""; fails=0
  while :; do
    [ -e $G/STOP ] && { kill_cells $m; log "STOP"; exit 0; }
    # drop finished cells from the in-flight list
    nf=""; for c in $INFLIGHT; do IFS=: read co p r <<< "$c"; pgrep -f "rig.py --corpus $co .* matrix --models $m --prs $p --roles $r\$" >/dev/null && nf="$nf $c"; done; INFLIGHT=$nf
    if [ -n "$INFLIGHT" ] && ci_agents; then log "CI agent run active: kill in-flight cells of $m:$INFLIGHT"; kill_cells $m; sleep 120; continue; fi
    todo=""; for c in $CELLS; do IFS=: read co p r <<< "$c"; done_cell $m $co $p $r || case " $INFLIGHT " in *" $c "*) ;; *) todo="$todo $c";; esac; done
    [ -z "$todo" ] && [ -z "$INFLIGHT" ] && break
    n=$(echo $INFLIGHT | wc -w)
    if [ -n "$todo" ] && [ $n -lt 4 ]; then
      if ci_soon; then [ $n -eq 0 ] && sleep 120 || sleep 60; continue; fi
      if ! gw_ok; then fails=$((fails+1)); log "gateway not ok ($fails)"; [ $fails -ge 5 ] && { log "gateway down, give up"; exit 1; }; sleep 300; continue; fi
      fails=0; c=$(echo $todo | awk '{print $1}'); IFS=: read co p r <<< "$c"
      tries=$(grep -c "start $m $c\$" $G/gate.log); [ $tries -ge 3 ] && { log "skip $m $c after 3 tries"; CELLS=$(echo "$CELLS" | sed "s/$c//"); continue; }
      log "start $m $c"
      (cd $ROOT/agentic && MAC_SHARED=1 TIMEOUT_SCALE=2 nohup python3 rig.py --corpus $co --pipeline $PIPE --salvage-final-message matrix --models $m --prs $p --roles $r >> run.log 2>&1 &)
      INFLIGHT="$INFLIGHT $c"; sleep 25; continue
    fi
    sleep 60
  done
  rm -f $ROOT/mac.model; log "model $m done"
done
log "gate done"
