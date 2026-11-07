# Oracle A1 (free forever): auto-retry until a machine frees up

Why: A1.Flex is Always Free (up to 4 OCPU / 24 GB), but Ashburn answers "Out of host capacity" most of the time
(2026-11-07, every try by hand). The E5.Flex we use meanwhile runs on the 30-day trial credit only.
One W6 bot needs ~200 MB RAM and ~1-5 % of a core (OBSERVED on E5 + Azure), so **A1 1 OCPU / 6 GB is plenty**.

`tools/oci_a1_retry.sh` runs on the E5 server and asks Oracle for one A1 about once a minute, rotating the
availability domains, until one is created. All on the E5 (prompt `ubuntu@w6`), in `~/mev-forge`.

## 1. Oracle CLI (once, ~2 min)

```bash
sudo apt-get install -y python3-venv
python3 -m venv ~/oci-cli && ~/oci-cli/bin/pip install -q oci-cli
sudo ln -sf ~/oci-cli/bin/oci /usr/local/bin/oci
oci --version
```

## 2. API key (once, ~10 min)

Two numbers from the console first (they are ids, not secrets):

| Need | Where in the console |
|---|---|
| **user OCID** | top right profile icon → **My profile** → OCID → Copy |
| **tenancy OCID** | profile icon → **Tenancy: …** → OCID → Copy |

```bash
oci setup config
```

| It asks | Answer |
|---|---|
| location for the config | Enter (default `~/.oci/config`) |
| user OCID | paste |
| tenancy OCID | paste |
| region | `us-ashburn-1` |
| generate a new API signing key pair? | `Y` |
| key directory / name | Enter, Enter |
| passphrase | Enter (none) |

Then give Oracle the PUBLIC half:

```bash
cat ~/.oci/oci_api_key_public.pem
```
Console → profile icon → **My profile** → **API keys** (left, under Resources) → **Add API key** →
**Paste a public key** → paste the whole block (with the BEGIN / END lines) → **Add**.

Test (wait ~1 min after adding):
```bash
oci iam region list --output table
```
A table of regions = the key works. The private key stays in `~/.oci` on this server: never in the repo or a chat.

## 3. Check what the script will use (creates nothing)

```bash
git pull
./tools/oci_a1_retry.sh --discover
```
Must show: your tenancy, 3 availability domains, an `ocid1.image…` (Ubuntu 24.04 for A1),
an `ocid1.subnet…` for `public subnet-w6-vcn`, and `1 key line(s)`.

## 4. Start it (runs in the background)

```bash
nohup ./tools/oci_a1_retry.sh > ~/a1_retry.log 2>&1 &
tail -f ~/a1_retry.log
```
Ctrl-C stops only the `tail`, not the script. Lines look like `try 37 …AD-2: out of capacity`.
With `ALERT_WEBHOOK` exported first, it pings Discord on success.

| Line | Means |
|---|---|
| `out of capacity` | normal: it keeps trying |
| `too many requests: waiting 5 min` | Oracle slowed us down: normal |
| `✅ CREATED in …` | done: the instance `w6-a1` exists, the script stopped |
| `LIMIT reached` / `API key / permission problem` | it stopped: paste the line to Claude |

Stop it by hand: `pkill -f oci_a1_retry`.

## 5. After `✅ CREATED`

Console → Compute → Instances → **w6-a1** → copy its Public IP. Log in with the SAME key as the E5
(`ssh -i ~/.ssh/oracle_w6.key ubuntu@<new IP>`), then: Docker, deploy key, clone, `.env`, build, start the bot
(the same steps as the E5). When the bot runs there: **terminate the E5** (Actions → Terminate) so nothing
is ever billed after the trial.
