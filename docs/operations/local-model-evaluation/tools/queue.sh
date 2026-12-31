#!/bin/bash
# Parallel queue for long batches (sanitized copy of the audit's driver script).
# Each step = up to N workers of the SAME model that share the host lock (MAC_SHARED=1). Steps run one after
# another, so only one model is loaded at a time. Finished cells are skipped, so a step can be run again.
#
# NEVER restart this script while the step it is running is still listed: the new copy starts the same cells
# again and you get duplicate cells (this happened once in the audit: 19 duplicates).
#
# Edit the step list at the bottom, then:   nohup tools/queue.sh >> queue.log 2>&1 &
ROOT="${AUDIT_ROOT:-$(cd "$(dirname "$0")" && pwd)}"
PIPE="${QUEUE_PIPELINE:-019fd84e}"
SEEDED=p01,p02,p03,p04,p05,p07,p08,p09,p10,p11,p12,p13,p15,p16,p17
REAL=round-01,round-02,round-03,round-04,round-05,round-06,round-07,round-08,round-09,round-10,round-11,round-12
log(){ echo "[$(date -u +%F\ %H:%M:%S)] $*" >> $ROOT/driver.log; }
chunk(){ echo "$1" | tr ',' '\n' | awk -v n=$2 -v k=$3 'NR%n==k' | paste -sd, -; }   # list, workers, index
# authorsP <model> <rep> <task list> [workers]
authorsP(){ local m=$1 rep=$2 list=$3 n=${4:-3}; log "authorsP $m rep$rep x$n start"
  for k in $(seq 0 $((n-1))); do t=$(chunk "$list" $n $k); [ -n "$t" ] && (cd $ROOT/authors-rig && MAC_SHARED=1 python3 rig.py matrix --models $m --harnesses codex --rep $rep --tasks "$t" >> run.log 2>&1) & sleep 20; done; wait; log "authorsP $m rep$rep end"; }
# agenticP <model> <corpus> <point list> [workers]      TS=<time-limit scale> (default 1)
agenticP(){ local m=$1 corpus=$2 list=$3 n=${4:-4}; log "agenticP $m $corpus x$n start"
  for k in $(seq 0 $((n-1))); do t=$(chunk "$list" $n $k); [ -n "$t" ] && (cd $ROOT/agentic && MAC_SHARED=1 TIMEOUT_SCALE=${TS:-1} python3 rig.py --corpus $corpus --pipeline $PIPE --salvage-final-message matrix --models $m --prs "$t" >> run.log 2>&1) & sleep 20; done; wait; log "agenticP $m $corpus end"; }

# ---- steps (example: one candidate on both reviewer sets) ----
MODEL="${1:?usage: queue.sh <model>}"
TS=2 agenticP "$MODEL" seeded $SEEDED 4
TS=2 agenticP "$MODEL" corpus2 $REAL 4
log "queue done"
