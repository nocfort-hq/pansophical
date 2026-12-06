# Running Pansophical as a sidecar

Use `pansophical proxy` when your agent runs as a service and nobody starts it with a command you can wrap: a Kubernetes pod, an ECS task, a docker compose service or a systemd unit. It runs the same model proxy as `pansophical record`, and writes the same recordings. Design: [decision note 0006](decisions/0006-sidecar-proxy-env-and-identity.md).

```sh
pansophical proxy --upstream https://api.openai.com/v1 --rotate 1h --keep 14d
# prints http://127.0.0.1:7080; set OPENAI_BASE_URL=http://127.0.0.1:7080 in the agent
```

- Name the agent with `--agent support-bot`; it is written on every recorded call. Without it, the host name is used (in Kubernetes, the pod name). Names need not be unique: every run gets its own recording.
- An agent that calls OpenAI and Anthropic needs only one proxy: name each upstream, and each is served under its name (decision note 0012). Models from the same provider always share one upstream, because the model is just a field in the request.

  ```sh
  pansophical proxy --upstream openai=https://api.openai.com/v1 --upstream anthropic=https://api.anthropic.com
  # OPENAI_BASE_URL=http://127.0.0.1:7080/openai  ANTHROPIC_BASE_URL=http://127.0.0.1:7080/anthropic
  ```

  A single unnamed `--upstream` works as before, with no path prefix. Ollama needs its own proxy, because Ollama clients read `OLLAMA_HOST` as a host and port with no path.
- The provider is guessed from the URL (`api.anthropic.com` is Anthropic, port 11434 is Ollama, anything else is OpenAI-compatible); `--provider` overrides it.
- Set `--rotate` for long-running services, so each recording part stays a manageable size, and `--keep` to delete old recordings.
- Write recordings to a mounted volume (`--out` or `PANSOPHICAL_OUT`), or they vanish with the container. On Linux, `proxy` and `mcp --http` warn at start-up when `--out` is on the container's own disk (overlay) or in memory (tmpfs), and `--require-durable-out` makes them refuse to start instead. `doctor` shows the same check. To enforce it across a cluster, see [Kubernetes policy](#require-a-volume-for-recordings) below.
- If copies are being dropped under heavy load (the warning at the end, or `dropped` in `/healthz`), give the queue more room with `--queue-size` (default 1,024 calls) and `--queue-memory` (default 512MiB). Copies are dropped only when the disk can't keep up, so a faster disk helps more than a bigger queue.
- If the container has a memory limit, set `--queue-memory` well below it. The default queue may hold 512MiB, so a limit under that lets the kernel kill the container (an out-of-memory kill) before the queue starts dropping copies. A kill loses the copies still waiting and cannot mark them as a gap; the next start seals the recording as ended unexpectedly. Leave about 100MiB for the proxy itself.
- Recordings are encrypted. Give the sidecar only the recording public key (`--encrypt-to` or `PANSOPHICAL_ENCRYPT_TO`), so decryption happens only where you keep the private key. See [Keys and encryption](keys.md).
- `GET /healthz` answers 200 while the proxy runs. Its `recording` field says `degraded` if records are being lost, for example on a full disk; by default the proxy keeps forwarding either way.
- `--require-record` (off by default) is for teams whose rules say "no recording, no agent". While recording is known to be broken, new calls get HTTP 503 with `Retry-After: 1` and a JSON error naming Pansophical, instead of going out unrecorded, and each refusal is recorded as `pansophical.refused` when the recording can take it. It cannot take back a call that was already forwarded if its copy is lost afterwards: that is still a gap. `record` and `mcp` take the same flag (MCP clients get a JSON-RPC error).
- SIGTERM stops it: requests in flight get up to 25 seconds, then the recording is sealed.
- Add `--otlp 127.0.0.1:4318` to also receive OpenTelemetry traces.
- `pansophical env http://127.0.0.1:7080` prints the variables for the agent; `--format dotenv` writes a compose `env_file`, `--format powershell` a PowerShell script.

**Rollback:** point the agent's base URL back at the provider and remove the sidecar. Nothing else changes.

## Kubernetes

Containers in a pod share `127.0.0.1`, so the default address works.

```yaml
spec:
  containers:
    - name: agent
      image: example/agent:1.0
      env:
        - name: OPENAI_BASE_URL
          value: http://127.0.0.1:7080
    - name: pansophical
      image: ghcr.io/nocfort-hq/pansophical:0.1.0   # published from v0.1.0
      args: ["proxy", "--upstream", "https://api.openai.com/v1", "--out", "/recordings", "--rotate", "1h",
             "--key", "/keys/signing.key", "--encrypt-to", "/keys/recording.pub"]
      volumeMounts:
        - { name: recordings, mountPath: /recordings }
        - { name: keys, mountPath: /keys, readOnly: true }
      livenessProbe:
        httpGet: { path: /healthz, port: 7080 }
        periodSeconds: 10
  restartPolicy: Always
  volumes:
    - name: recordings
      persistentVolumeClaim: { claimName: agent-recordings }
    - name: keys
      secret: { secretName: pansophical-keys }   # signing.key and recording.pub only
```

The secret holds a signing private key made with `nocfort-adr keygen` and the public half of a recording key made with `pansophical keygen --recording`. The recording **private** key stays off the cluster, so the sidecar writes encrypted recordings it cannot read; decrypt them on your own machine with `--decrypt-key` (see [Keys and encryption](keys.md)). Without `--key` and `--encrypt-to`, Pansophical creates both keys inside the container on first start, and they are lost when the container is replaced, along with any way to read the recordings. Replicas can share both keys; each process still writes its own chain.

### Require a volume for recordings

A Kyverno policy can reject any pod whose Pansophical container has no volume mounted at its recordings folder. This example assumes the container is named `pansophical` and records to `/recordings`; change both to match your setup, and try it with `validationFailureAction: Audit` first. Pansophical does not install it.

```yaml
apiVersion: kyverno.io/v1
kind: ClusterPolicy
metadata:
  name: pansophical-recordings-need-a-volume
spec:
  validationFailureAction: Enforce
  rules:
    - name: recordings-volume
      match:
        any:
          - resources:
              kinds: ["Pod"]
      preconditions:
        any:
          - key: "{{ request.object.spec.containers[?name=='pansophical'] | length(@) }}"
            operator: GreaterThan
            value: 0
      validate:
        message: "The pansophical container must mount a volume at /recordings, or its recordings are lost when the pod stops."
        deny:
          conditions:
            all:
              - key: "{{ request.object.spec.containers[?name=='pansophical'].volumeMounts[?mountPath=='/recordings'][] | length(@) }}"
                operator: Equals
                value: 0
```

Adding `--require-durable-out` to the container's arguments gives the same protection on one pod without a cluster policy.

## Amazon ECS

With the `awsvpc` network mode, containers in a task share `127.0.0.1`.

```json
{
  "name": "pansophical",
  "image": "ghcr.io/nocfort-hq/pansophical:0.1.0",
  "command": ["proxy", "--upstream", "https://api.openai.com/v1", "--out", "/recordings", "--rotate", "1h",
              "--key", "/keys/signing.key", "--encrypt-to", "/keys/recording.pub"],
  "essential": false,
  "healthCheck": { "command": ["CMD", "pansophical", "env", "http://127.0.0.1:7080"], "interval": 10 },
  "mountPoints": [
    { "sourceVolume": "recordings", "containerPath": "/recordings" },
    { "sourceVolume": "keys", "containerPath": "/keys", "readOnly": true }
  ]
}
```

`essential: false` means the task keeps running if the sidecar stops. Set the agent container's `OPENAI_BASE_URL` to `http://127.0.0.1:7080` and give it a `dependsOn` on the sidecar with condition `HEALTHY`.

## Docker compose

Compose containers do not share `127.0.0.1`, so the proxy listens on all addresses inside the compose network and prints a warning. Do not publish its port to the host.

```yaml
services:
  agent:
    image: example/agent:1.0
    environment:
      OPENAI_BASE_URL: http://pansophical:7080
    depends_on: [pansophical]
  pansophical:
    image: ghcr.io/nocfort-hq/pansophical:0.1.0
    command: ["proxy", "--upstream", "https://api.openai.com/v1", "--listen", "0.0.0.0:7080", "--out", "/recordings", "--rotate", "1h",
              "--key", "/keys/signing.key", "--encrypt-to", "/keys/recording.pub"]
    volumes: ["./recordings:/recordings", "./keys:/keys:ro"]
    restart: unless-stopped
```

## Who asked

If your app sends who a call is for, every model call records it as `on_behalf_of`, always marked as not verified:

- OpenAI `safety_identifier` or `user`, and `metadata.user_id` (OpenAI and Anthropic) are read automatically.
- A header of your own: `--identity-header X-Helpdesk-Operator`, or `PANSOPHICAL_IDENTITY_HEADERS=X-Helpdesk-Operator` in a container. Credential headers such as `Authorization` are refused.

Prefer opaque IDs over emails or names: the value is written into the recording as sent.
