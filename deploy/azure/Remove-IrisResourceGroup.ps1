<#
  The $35 kill switch (HOSTING.md 4.2): deletes the resource group that holds
  everything Iris's VM costs, so spending stops completely.

  Runs in the Automation account in iris-ops, as a PowerShell 7.2 runbook,
  started by the budget's action group. It signs in with the account's
  system-assigned managed identity, which has Contributor on iris-rg only.

  Two Automation variables (not encrypted; neither is a secret):
    IrisTargetResourceGroup   "iris-rg" (point it at a throwaway group for
                              the "Test action group" check, then set it back)
    IrisSubscriptionId        the subscription id
#>
param(
    # The action group passes the alert payload; it isn't needed.
    [Parameter(Mandatory = $false)] [object] $WebhookData
)
$ErrorActionPreference = 'Stop'

$rg  = Get-AutomationVariable -Name 'IrisTargetResourceGroup'
$sub = Get-AutomationVariable -Name 'IrisSubscriptionId'
if ([string]::IsNullOrWhiteSpace($rg) -or $rg -eq 'iris-ops') {
    throw "IrisTargetResourceGroup is empty or names the ops group; refusing."
}

Connect-AzAccount -Identity | Out-Null
Set-AzContext -Subscription $sub | Out-Null

$group = Get-AzResourceGroup -Name $rg -ErrorAction SilentlyContinue
if ($null -eq $group) {
    Write-Output "Resource group $rg does not exist; nothing to delete."
    return
}
Write-Output "Budget alert: deleting resource group $rg and everything in it."
Remove-AzResourceGroup -Name $rg -Force | Out-Null
Write-Output "Deleted $rg."
