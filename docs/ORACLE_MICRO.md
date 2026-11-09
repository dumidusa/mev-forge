# Backup server: Oracle E2.1.Micro (Always Free) - 2026-11-09

Why: the E5 trial server ends ~Dec 6-7, and the free A1 (ARM, 6 GB) has been "out of capacity" in Ashburn for
1,176+ tries (OBSERVED). The AMD **VM.Standard.E2.1.Micro** is also Always Free (2 per account) and usually
available, but it is small: **1 OCPU (1/8 of a core, burst), 1 GB RAM**. So first prove the bot fits.

```text
1 measure (E5, now, $0) ──► fits? ──► 2 ask for a Micro ──► 3 swap ──► 4 copy image + .env ──► 5 run + compare
```

## 1. Does the bot fit in 1 GB? (on the E5, while the dry run runs)

```bash
docker stats --no-stream --format '{{.Name}}  mem {{.MemUsage}}  cpu {{.CPUPerc}}' w57-oracle
# again after a busy hour (a crash wave = more positions + quotes):
docker stats --no-stream --format '{{.Name}}  mem {{.MemUsage}}  cpu {{.CPUPerc}}' w57-oracle
```

| bot memory (peak) | Micro? |
|---|---|
| < 500 MB | ✅ fits (with 2 GB swap as a safety net) |
| 500-800 MB | ⚠️ tight: only with swap, watch for slow decisions |
| > 800 MB | ❌ no: use the GitHub Student Pack credit (DigitalOcean / Azure) instead |

CPU: the Micro is ~1/8 of a core with bursts. Decision time on the E5 is 3-6.7 s (OBSERVED, RPC-bound, not CPU),
so CPU should matter less than memory (ASSUMED until step 5 measures it).

## 2. Ask for a Micro (same script as the A1, another shape)

```bash
cd ~/mev-forge && git pull
A1_SHAPE=VM.Standard.E2.1.Micro A1_SLEEP=120 nohup ./tools/oci_a1_retry.sh > ~/micro_retry.log 2>&1 &
tail -f ~/micro_retry.log      # "CREATED" -> Console -> Compute -> Instances -> w6-micro (public IP)
```
It names the instance `w6-micro` (the A1 script keeps asking for `w6-a1` at the same time: different names).
The Micro exists only in some ADs: "other error" lines for the other ADs are normal.

## 3. Swap (on the Micro, once)

```bash
sudo fallocate -l 2G /swapfile && sudo chmod 600 /swapfile && sudo mkswap /swapfile && sudo swapon /swapfile
echo '/swapfile none swap sw 0 0' | sudo tee -a /etc/fstab
sudo apt-get update && sudo apt-get install -y docker.io git && sudo usermod -aG docker ubuntu   # then log out + in
```

## 4. Copy the image (do NOT build on 1 GB) + the repo + .env

From the E5 (same CPU type, x86, so the image runs as it is):
```bash
docker save liqbot:latest | gzip | ssh ubuntu@<micro IP> 'gunzip | docker load'
ssh ubuntu@<micro IP> 'git clone -b claude/confident-allen-p5vts2 https://github.com/dumidusa/mev-forge.git'
scp ~/mev-forge/.env ubuntu@<micro IP>:mev-forge/.env && ssh ubuntu@<micro IP> 'chmod 600 mev-forge/.env'
```
(.env is copied server to server, never shown. Keys for W6 live: `~/mev-keys` the same way, `chmod 700`.)

## 5. Run the same dry run there, with a memory limit, and compare

```bash
cd ~/mev-forge && docker run -d --name micro-dry --memory 800m --memory-swap 2g --env-file .env \
  -u $(id -u):$(id -g) -v $PWD/results:/app/results -v $PWD/data:/app/data liqbot:latest \
  detect -modules m1 -modules-config config/base_modules_w6dry.json -m1-wait-batch \
  -flashblocks=false -rps 3 -poll 2s -range-whole -range-blocks 20 -m1-wait-max 10 \
  -duration 24h -out-dir results/10-detect-live/micro
```
⚠️ Two bots on ONE dRPC key share its free limit (2026-11-09: a Mac test on the same key caused 429s). Run the
Micro test for ~1 h with the E5 stopped, or with another free key.

Pass = after 1 h: `NO_BLOCK` ≤ 5, decision times like the E5 (3-7 s), no "OOMKilled"
(`docker inspect -f '{{.State.OOMKilled}}' micro-dry` → false).
