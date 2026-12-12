#!/usr/bin/env bash
# Example wreckage external plugin (type: exec)
# Reads PluginRequest JSON on stdin: {"action":"list"|"enrich","namespace":"...","service":"..."}
# Outputs PluginResponse JSON on stdout.

set -euo pipefail

# Consume stdin (parse with jq in a real plugin to filter by action/namespace/service)
_req=$(cat)

cat <<'EOF'
{
  "alerts": [
    {
      "name": "SentryUnhandledExceptionSpike",
      "severity": 2,
      "state": "firing",
      "summary": "412 unhandled SearchTimeoutError events in last 5m (release search@3.18.0)",
      "labels": {
        "namespace": "search",
        "service": "search-api"
      }
    }
  ],
  "errorClusters": [
    {
      "source": "sentry",
      "message": "SearchTimeoutError: WildcardQuery exceeded 4500ms budget",
      "count": 412
    }
  ]
}
EOF
