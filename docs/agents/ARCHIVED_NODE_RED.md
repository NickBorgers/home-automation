# Archived Node-RED Reference

Read this only when the Go code and docs cannot explain an original design intent.


The system was originally implemented in Node-RED and has been fully migrated to Go. Node-RED is no longer in use. The archived flows are retained only as a historical reference for understanding original design intent when the Go implementation's behavior is unclear.

**⚠️ WARNING:** `docs/archive/flows.json` is ~650KB. Do NOT read it all at once. Only consult it as a last resort when Go code and docs are insufficient. Use targeted searches:

```bash
# Search patterns
grep -A 5 '"label":"Music"' docs/archive/flows.json              # Find a flow
grep -A 20 '"name":"Pick Appropriate Music"' docs/archive/flows.json  # Find function node
grep -n "isNickHome" docs/archive/flows.json                     # Find state variable usage
```

