# Deploying the hosted server

How to put Iris on one Azure VM behind Cloudflare Tunnel, as `HOSTING.md` describes, with the $35 kill switch. Matt runs these steps once. Nothing here has been run yet: every `[CONFIRM]` below is still open.

The real hostnames, the tunnel id, the key server URL and the service token never go in this repo (it is public). They live on the VM (`/etc/iris/`, `/etc/cloudflared/`) and in Matt's own config folder.

| File | What it is |
|---|---|
| `iris.service` | the systemd unit (`User=iris`, hardening, `EnvironmentFile=/etc/iris/keyserver.env`) |
| `install-vm.sh` | installs or updates Iris from a GitHub release, SHA-256 checked |
| `cloudflared.example.yml` | the tunnel's ingress rules: website and admin SSH |
| `check.sh` | the post-install checks (HOSTING.md 5.4 step 7) |
| `azure/create-vm.sh` | creates `iris-rg` (VM, disk, NIC, IP, NSG) and `iris-ops` |
| `azure/Remove-IrisResourceGroup.ps1` | the budget runbook: deletes `iris-rg` |

## 1. Price it [CONFIRM]

In the Azure pricing calculator, price a Standard_B2s, a 64 GiB Standard SSD and a Standard static public IP in the region you pick (East US by default). Expect roughly $1 a day. Note the real daily rate: it sets the alert threshold in step 2.

## 2. The kill switch, before the VM exists

Set up the budget first, so the VM is never running without it.

1. **Create the groups and the VM network.** `deploy/azure/create-vm.sh eastus ~/.ssh/id_ed25519.pub` creates `iris-rg` and `iris-ops`, then the NSG (one inbound rule, deny all, priority 100), VNet, Standard public IP (outbound only), NIC and VM. Read the script first: it creates billable resources. If you'd rather create the VM after the budget, run only its first two `az group create` lines now.
2. **Automation account** in `iris-ops` (portal: Automation Accounts → Create; Basic plan). Under **Identity**, turn on the system-assigned identity. Then in `iris-rg` → **Access control (IAM)** → Add role assignment: **Contributor**, to that managed identity, scope `iris-rg` only.
3. **Variables** in the Automation account (Shared resources → Variables), both plain strings, not encrypted:
   - `IrisTargetResourceGroup` = `iris-rg`
   - `IrisSubscriptionId` = the subscription id
4. **Runbook**: Runbooks → Import a runbook → `deploy/azure/Remove-IrisResourceGroup.ps1`, type PowerShell, runtime 7.2. Publish it. [CONFIRM the Az modules are present in the 7.2 runtime; add `Az.Accounts` and `Az.Resources` if not.]
5. **Action group** in `iris-ops` (Monitor → Alerts → Action groups → Create): one action of type **Automation Runbook**, source **User**, pick the account and the runbook. The portal creates the runbook's webhook.
6. **Budget** on `iris-rg` (Cost Management → Budgets → Add, scope `iris-rg`):
   - amount **$35**, reset period **Annually**, start date in the current month
   - alert conditions: **Actual 50%** and **Actual 80%** emailing Matt; **Actual 85%** with the action group from 5

   Firing at 85% (about $30) leaves room for Cost Management's 8–24 hour delay at about $1 a day. Once the real daily rate is known, lower the 85% if a day costs more.
7. **Test it [MUST].** Create a throwaway group (`az group create -n iris-killtest -l eastus`), set `IrisTargetResourceGroup` to `iris-killtest`, and give the managed identity Contributor on it. In the action group, press **Test action group**. The runbook's job output should say "Deleted iris-killtest", and the group should be gone. Set the variable back to `iris-rg`. This is acceptance criterion 9.

[CONFIRM] Automation's free job minutes cover this (one short job). Azure for Students disables the whole subscription when its credit runs out, so a failed runbook costs at most the rest of the credit, never a bill.

## 3. Cloudflare

1. **Tunnel for the VM.** In Cloudflare Zero Trust → Networks → Tunnels, create a tunnel named `iris-web` (cloudflared connector). Add two public hostnames: the website (for example `iris.<domain>`) to `http://127.0.0.1:8787`, and an SSH hostname to `ssh://127.0.0.1:22`. Leave **HTTP Host Header** unset: Iris checks the Host against `public_host`. Copy the connector token for step 4.

   (A locally managed tunnel works too: `cloudflared tunnel create iris-web` on the VM and `/etc/cloudflared/config.yml` from `cloudflared.example.yml`.)
2. **Access on the key server.** Zero Trust → Access → Service Auth → create a **service token** (for example `iris-keys`), and save the client id and secret. Then add an Access application for the key server's hostname with a **Service Auth** policy that allows that token. Keep the secret path in the URL as a second layer [DEFAULT].

   Before turning the policy on, make sure everything that fetches keys has the token, or it falls back to its cached keys file:
   - your own machine's main install (`iris keyserver-token`, below)
   - the VM (step 4)
   - the team: put the client id and secret on two lines in `~/.config/iris-keyserver/access-token` (mode 600), then send them the new commands from `keyserver/scripts/team-command.sh`, which now carry the token. Re-running the installer keeps their clips.

   For an existing install, without reinstalling:
   ```sh
   IRIS_KEYSERVER_CLIENT_ID=… IRIS_KEYSERVER_CLIENT_SECRET=… ~/.local/share/iris/bin/iris keyserver-token -config ~/.local/share/iris/iris.json
   ```
3. **Upload and video limits [CONFIRM].** The free plan's 100 MB request body limit is above the 10 MB script cap. Read Cloudflare's current terms on serving video through the free plan before relying on it; if they object, the fallback is opening 443 on the VM, which is a separate decision.

## 4. Install on the VM

Port 22 is closed, so the first commands go through the Azure agent:

```sh
az vm run-command invoke -g iris-rg -n iris-vm --command-id RunShellScript --scripts '
  set -e
  apt-get update -q && apt-get install -yq git
  git clone --depth 1 https://github.com/shtmthw/Iris.git /opt/iris-src
  /opt/iris-src/deploy/install-vm.sh
  cloudflared service install <TUNNEL-TOKEN>
  sed -i "s/^#\?PasswordAuthentication.*/PasswordAuthentication no/" /etc/ssh/sshd_config
  systemctl reload ssh'
```

From then on, SSH goes through the tunnel (HOSTING.md 5.3). On your machine, add to `~/.ssh/config`:

```
Host iris-vm
  HostName ssh-iris.<domain>
  User matt
  ProxyCommand cloudflared access ssh --hostname %h
```

The serial console (boot diagnostics is on) is the fallback.

On the VM, as root:

1. `/etc/iris/iris.json`: copy `iris/iris.hosted.example.json` and set `public_host`, `contact_url`, `contact_email` and `keys.server_url`. Mode 0644.
2. `/etc/iris/keyserver.env`, mode 0600, owner root:
   ```
   IRIS_KEYSERVER_CLIENT_ID=…
   IRIS_KEYSERVER_CLIENT_SECRET=…
   ```
3. `/opt/iris-src/deploy/install-vm.sh` again. It checks the config as the `iris` user, starts the service and waits for it.
4. `/opt/iris-src/deploy/check.sh iris.<domain>`. Every line should say `ok`.
5. From your own browser, open `https://iris.<domain>`: no login, every tab there (Find footage, From a script, Leads). On the key panel, "Key server token: set".
6. **Confirm** what the spec marks `[CONFIRM on deploy]`: in `/srv/iris/data/logs/audit.log`, a request you made shows your own IP (from `CF-Connecting-IP`) and `iris.log` has no `unknown host` refusals, which shows cloudflared kept the Host header.
7. `az network nsg rule list -g iris-rg --nsg-name iris-nsg -o table` lists only `deny-all-inbound` (criterion 8).

## 5. Updating

Release from your machine as usual (`scripts/release.sh`), then on the VM:

```sh
sudo /opt/iris-src/deploy/install-vm.sh          # newest release
sudo /opt/iris-src/deploy/install-vm.sh v0.6.0   # or a given one
```

It downloads the binary, checks its SHA-256 against the release's `SHA256SUMS`, replaces `/usr/local/bin/iris` and restarts the service. Running requests are marked `cancelled` on the graceful stop. `git -C /opt/iris-src pull` first if the unit or scripts changed.

## 6. When the credit runs out

At the 85% alert the runbook deletes `iris-rg`: the VM, its disk and every request, script and lead on it. Nothing is backed up (HOSTING.md 4.2). To keep the lead list, copy it off first, while you still can:

```sh
ssh iris-vm sudo cat /srv/iris/data/leads/leads.json > leads-$(date +%F).json
```
