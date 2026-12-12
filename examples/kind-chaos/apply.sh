#!/usr/bin/env bash
# Deploy realistic broken workloads (plus 1 healthy control pod) into a local kind cluster
# to live-test wrkg against a real Kubernetes API server.
set -euo pipefail

NS="wrkg-chaos"
KUBECTL="${KUBECTL:-kubectl}"

echo "Creating namespace ${NS}..."
"$KUBECTL" create namespace "$NS" --dry-run=client -o yaml | "$KUBECTL" apply -f -

# 1. OOMKilled with a real Deployment rev 1 -> rev 2 diff (128Mi -> 24Mi)
echo "Deploying checkout-api (rev 1 -> rev 2 OOMKill)..."
"$KUBECTL" -n "$NS" apply -f - <<'EOF'
apiVersion: apps/v1
kind: Deployment
metadata:
  name: checkout-api
spec:
  replicas: 1
  selector:
    matchLabels:
      app: checkout-api
  template:
    metadata:
      labels:
        app: checkout-api
    spec:
      containers:
        - name: api
          image: busybox:1.36
          command: ["sh", "-c", "echo 'level=info msg=\"checkout-api v1 ready\"'; sleep 3600"]
          env:
            - name: CACHE_TTL
              value: "60s"
            - name: STRIPE_API_KEY
              value: "sk_live_test_old_secret_value"
          resources:
            requests:
              memory: 64Mi
            limits:
              memory: 128Mi
EOF

sleep 2

"$KUBECTL" -n "$NS" apply -f - <<'EOF'
apiVersion: apps/v1
kind: Deployment
metadata:
  name: checkout-api
spec:
  replicas: 1
  selector:
    matchLabels:
      app: checkout-api
  template:
    metadata:
      labels:
        app: checkout-api
    spec:
      containers:
        - name: api
          image: busybox:1.36
          command:
            - sh
            - -c
            - |
              echo 'level=info msg="checkout-api v2 starting" cache_ttl=600s'
              echo 'level=warn msg="high memory watermark reached" limit_mb=24'
              awk 'BEGIN{a="xxxxxxxxxxxxxxxx"; while(1) a=a a}'
          env:
            - name: CACHE_TTL
              value: "600s"
            - name: STRIPE_API_KEY
              value: "sk_live_test_rotated_secret_value"
          resources:
            requests:
              memory: 16Mi
            limits:
              memory: 24Mi
EOF

# 2. CrashLoopBackOff with a real rev 1 -> rev 2 env var rename diff
echo "Deploying ledger-worker (rev 1 -> rev 2 CrashLoopBackOff)..."
"$KUBECTL" -n "$NS" apply -f - <<'EOF'
apiVersion: apps/v1
kind: Deployment
metadata:
  name: ledger-worker
spec:
  replicas: 1
  selector:
    matchLabels:
      app: ledger-worker
  template:
    metadata:
      labels:
        app: ledger-worker
    spec:
      containers:
        - name: worker
          image: busybox:1.36
          command: ["sh", "-c", "sleep 3600"]
          env:
            - name: LEDGER_DB_URL
              value: "postgres://admin:SuperSecret99@db.internal:5432/ledger"
EOF

sleep 2

"$KUBECTL" -n "$NS" apply -f - <<'EOF'
apiVersion: apps/v1
kind: Deployment
metadata:
  name: ledger-worker
spec:
  replicas: 1
  selector:
    matchLabels:
      app: ledger-worker
  template:
    metadata:
      labels:
        app: ledger-worker
    spec:
      containers:
        - name: worker
          image: busybox:1.36
          command:
            - sh
            - -c
            - |
              echo 'level=info msg="starting ledger-worker"'
              echo 'level=error msg="failed to connect: LEDGER_DB_URL is empty" dsn="postgres://admin:SuperSecret99@db.internal:5432/ledger"'
              echo 'panic: runtime error: invalid memory address or nil pointer dereference'
              exit 2
          env:
            - name: LEDGER_DATABASE_DSN
              value: "postgres://admin:SuperSecret99@db.internal:5432/ledger"
EOF

# 3. Liveness Probe Kill (Exit 137 — NOT OOM!)
echo "Deploying auth-gateway (Liveness Probe SIGKILL exit 137)..."
"$KUBECTL" -n "$NS" apply -f - <<'EOF'
apiVersion: apps/v1
kind: Deployment
metadata:
  name: auth-gateway
spec:
  replicas: 1
  selector:
    matchLabels:
      app: auth-gateway
  template:
    metadata:
      labels:
        app: auth-gateway
    spec:
      terminationGracePeriodSeconds: 1
      containers:
        - name: gateway
          image: busybox:1.36
          command:
            - sh
            - -c
            - |
              trap '' TERM
              echo 'level=info msg="auth-gateway listening"'
              echo 'level=warn msg="JWKS lock contention causing /healthz timeouts"'
              sleep 3600
          livenessProbe:
            exec:
              command: ["false"]
            initialDelaySeconds: 2
            periodSeconds: 2
            failureThreshold: 1
EOF

# 4. ImagePullBackOff
echo "Deploying receipt-renderer (ImagePullBackOff)..."
"$KUBECTL" -n "$NS" apply -f - <<'EOF'
apiVersion: apps/v1
kind: Deployment
metadata:
  name: receipt-renderer
spec:
  replicas: 1
  selector:
    matchLabels:
      app: receipt-renderer
  template:
    metadata:
      labels:
        app: receipt-renderer
    spec:
      containers:
        - name: renderer
          image: ghcr.io/jpenagg/does-not-exist:v999
EOF

# 5. Pending / Unschedulable
echo "Deploying feature-ingestor (Pending / Insufficient memory)..."
"$KUBECTL" -n "$NS" apply -f - <<'EOF'
apiVersion: apps/v1
kind: Deployment
metadata:
  name: feature-ingestor
spec:
  replicas: 1
  selector:
    matchLabels:
      app: feature-ingestor
  template:
    metadata:
      labels:
        app: feature-ingestor
    spec:
      containers:
        - name: ingestor
          image: busybox:1.36
          command: ["sh", "-c", "sleep 3600"]
          resources:
            requests:
              memory: 500Gi
EOF

# 6. Healthy control workload (should NOT show up in wrkg)
echo "Deploying healthy-web (healthy control pod)..."
"$KUBECTL" -n "$NS" apply -f - <<'EOF'
apiVersion: apps/v1
kind: Deployment
metadata:
  name: healthy-web
spec:
  replicas: 1
  selector:
    matchLabels:
      app: healthy-web
  template:
    metadata:
      labels:
        app: healthy-web
    spec:
      containers:
        - name: web
          image: busybox:1.36
          command: ["sh", "-c", "sleep 3600"]
EOF

echo ""
echo "Done! Wait ~10s for crashes/probes to trigger, then run:"
echo "  ./wrkg -n ${NS}"
