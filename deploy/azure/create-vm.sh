#!/bin/sh
# Creates the hosted VM and its network (HOSTING.md 4.1, 5.1, 5.2) with the
# Azure CLI, signed in as Matt. Read it first: it creates billable resources.
#
#   deploy/azure/create-vm.sh eastus ~/.ssh/id_ed25519.pub
#
# Everything that costs money goes in iris-rg, so deleting that group (the
# budget runbook) stops all spending. Inbound traffic is denied outright: the
# website and admin SSH come in through Cloudflare Tunnel, which the VM opens
# outbound. The Standard public IP is there only for outbound access
# [CONFIRM: new VNets may lack default outbound access in this region].
set -eu
LOC=${1:?usage: create-vm.sh LOCATION SSH_PUBLIC_KEY}
KEY=${2:?usage: create-vm.sh LOCATION SSH_PUBLIC_KEY}
RG=iris-rg
OPS=iris-ops

az group create -n "$RG" -l "$LOC" -o none
az group create -n "$OPS" -l "$LOC" -o none

az network nsg create -g "$RG" -n iris-nsg -o none
# An explicit deny ahead of Azure's default inbound rules; no allow rule exists.
az network nsg rule create -g "$RG" --nsg-name iris-nsg -n deny-all-inbound --priority 100 \
  --direction Inbound --access Deny --protocol '*' \
  --source-address-prefixes '*' --source-port-ranges '*' \
  --destination-address-prefixes '*' --destination-port-ranges '*' -o none

az network vnet create -g "$RG" -n iris-vnet --address-prefix 10.20.0.0/16 \
  --subnet-name default --subnet-prefix 10.20.0.0/24 -o none
az network public-ip create -g "$RG" -n iris-ip --sku Standard --allocation-method Static -o none
az network nic create -g "$RG" -n iris-nic --vnet-name iris-vnet --subnet default \
  --network-security-group iris-nsg --public-ip-address iris-ip -o none

az vm create -g "$RG" -n iris-vm --image Ubuntu2404 --size Standard_B2s \
  --nics iris-nic --os-disk-size-gb 64 --storage-sku StandardSSD_LRS \
  --admin-username matt --ssh-key-values "$KEY" --authentication-type ssh -o none
# Boot diagnostics, for the serial console fallback (HOSTING.md 5.3).
az vm boot-diagnostics enable -g "$RG" -n iris-vm -o none

echo "Created iris-vm in $LOC. Inbound rules on iris-nsg:"
az network nsg rule list -g "$RG" --nsg-name iris-nsg --query "[?direction=='Inbound'].{name:name,access:access,priority:priority}" -o table
echo "Next: deploy/README.md, step 3 (bootstrap with az vm run-command)."
