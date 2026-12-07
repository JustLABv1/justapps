"use client";

import { useEffect, useState } from "react";
import { Bot, KeyRound, Plus, RefreshCw, Trash2 } from "lucide-react";
import { Alert } from "@/components/panelui/alert";
import { Badge } from "@/components/panelui/badge";
import { Button } from "@/components/panelui/button";
import { Dialog } from "@/components/panelui/dialog";
import { Field } from "@/components/panelui/field";
import { Input } from "@/components/panelui/input";
import { Select } from "@/components/panelui/select";
import { Switch } from "@/components/panelui/switch";
import { Tooltip } from "@/components/panelui/tooltip";
import { CodeBlock } from "@/components/CodeBlock";
import { ConfirmDialog } from "@/components/ConfirmDialog";
import { fetchApi } from "@/lib/api";
import { helmApi } from "@/lib/helm";

type Access = "pull" | "push";

type ServiceAccount = {
  id: string;
  name: string;
  access: Access;
  tokenPrefix: string;
  disabled: boolean;
  expiresAt: string | null;
  createdAt: string;
  rotatedAt: string | null;
  lastUsedAt: string | null;
};

type Issued = { serviceAccount: ServiceAccount; token: string };

const ACCESS_ITEMS = [
  { value: "pull", label: "Lesen (pull)" },
  { value: "push", label: "Lesen und veröffentlichen (push)" },
];
const EXPIRY_ITEMS = [
  { value: "30", label: "30 Tage" },
  { value: "90", label: "90 Tage" },
  { value: "365", label: "1 Jahr" },
  { value: "0", label: "Unbegrenzt" },
];

async function request<T>(path: string, method = "GET", body?: unknown): Promise<T> {
  const response = await fetchApi(path, {
    method,
    body: body === undefined ? undefined : JSON.stringify(body),
  });
  if (!response.ok) {
    const data = await response.json().catch(() => ({}));
    throw new Error(data.message || "Die Aktion konnte nicht abgeschlossen werden.");
  }
  return (response.status === 204 ? null : await response.json()) as T;
}

const formatDate = (value: string | null) =>
  value ? new Date(value).toLocaleDateString("de-DE", { day: "2-digit", month: "2-digit", year: "numeric" }) : null;

function accountStatus(account: ServiceAccount): { label: string; variant: "success" | "secondary" | "destructive" } {
  if (account.disabled) return { label: "Deaktiviert", variant: "secondary" };
  if (account.expiresAt && new Date(account.expiresAt) <= new Date()) return { label: "Abgelaufen", variant: "destructive" };
  return { label: "Aktiv", variant: "success" };
}

/** Space-owned credentials for CI pipelines and deployment tools. */
export function SpaceServiceAccountsModal({
  space,
  onOpenChange,
}: {
  space: { id: string; name: string };
  onOpenChange: (open: boolean) => void;
}) {
  const base = `/spaces/${space.id}/service-accounts`;
  const [accounts, setAccounts] = useState<ServiceAccount[]>([]);
  const [registryHost, setRegistryHost] = useState("");
  const [loading, setLoading] = useState(true);
  const [saving, setSaving] = useState(false);
  const [error, setError] = useState("");
  const [name, setName] = useState("");
  const [access, setAccess] = useState<Access>("push");
  const [expiry, setExpiry] = useState("365");
  const [issued, setIssued] = useState<Issued | null>(null);
  const [confirm, setConfirm] = useState<{ kind: "rotate" | "delete"; account: ServiceAccount } | null>(null);

  useEffect(() => {
    let active = true;
    void Promise.all([
      request<ServiceAccount[]>(base),
      helmApi.registryCharts().catch(() => null),
    ])
      .then(([list, registry]) => {
        if (!active) return;
        setAccounts(list);
        setRegistryHost(registry?.registryHost || window.location.host);
      })
      .catch((err: Error) => { if (active) setError(err.message); })
      .finally(() => { if (active) setLoading(false); });
    return () => { active = false; };
  }, [base]);

  const mutate = async (action: () => Promise<void>) => {
    setSaving(true);
    setError("");
    try {
      await action();
      setAccounts(await request<ServiceAccount[]>(base));
    } catch (err) {
      setError(err instanceof Error ? err.message : "Speichern fehlgeschlagen.");
    } finally {
      setSaving(false);
    }
  };

  const host = registryHost || "<host>";
  const repoUrl = `${typeof window === "undefined" ? "https:" : window.location.protocol}//${host}/api/v1/helm`;
  const ociUrl = `oci://${host}/spaces/${space.id}/charts`;
  // Long values live in variables so every line fits the dialog.
  const gitlabCI = `# JUSTAPPS_HELM_TOKEN als geschützte, maskierte CI/CD-Variable hinterlegen
publish-chart:
  image:
    name: alpine/helm
    entrypoint: [""]
  variables:
    REGISTRY: ${host}
    CHARTS: ${ociUrl}
  script:
    - printf '%s' "$JUSTAPPS_HELM_TOKEN" |
        helm registry login "$REGISTRY" --username ci --password-stdin
    - helm package ./chart --destination ./dist
    - helm push ./dist/*.tgz "$CHARTS"`;
  const repoCommands = `# Klassisches Helm-Repository, z. B. für JustCD
helm repo add justapps ${repoUrl} \\
  --username ci --password "$JUSTAPPS_HELM_TOKEN"
helm search repo justapps`;
  const ociCommands = `printf '%s' "$JUSTAPPS_HELM_TOKEN" |
  helm registry login ${host} --username ci --password-stdin

CHARTS=${ociUrl}
helm pull "$CHARTS/<chart>" --version <version>`;

  return (
    <>
      <Dialog open onOpenChange={(open) => { if (!saving) onOpenChange(open); }}>
        <Dialog.Content size="lg" className="max-w-3xl">
          <Dialog.Header
            title="Service Accounts"
            description={<>Zugänge für CI-Pipelines und Deployment-Werkzeuge. Sie gehören <strong className="font-medium text-foreground">{space.name}</strong>, nicht einer Person, und können nur Helm-Charts dieses Spaces lesen oder veröffentlichen.</>}
          />
          <Dialog.Body className="flex flex-col gap-4">
            {error && (
              <Alert variant="plain" tone="destructive">
                <Alert.Icon />
                <Alert.Title>{error}</Alert.Title>
              </Alert>
            )}
            {issued ? (
              <div className="flex flex-col gap-4">
                <Alert variant="plain" tone="success">
                  <Alert.Icon />
                  <Alert.Title>Token für „{issued.serviceAccount.name}“ erstellt</Alert.Title>
                  <Alert.Description>Kopieren Sie das Token jetzt. Es wird nicht noch einmal angezeigt.</Alert.Description>
                </Alert>
                <CodeBlock code={issued.token} label="Token" />
                {issued.serviceAccount.access === "push" && (
                  <CodeBlock code={gitlabCI} label="GitLab CI" filename=".gitlab-ci.yml" language="yaml" />
                )}
                <CodeBlock code={repoCommands} label="Helm-Repository" filename="Helm-Repository" language="bash" />
                <CodeBlock code={ociCommands} label="OCI-Registry" filename="OCI-Registry" language="bash" />
                <p className="text-xs text-muted-foreground">
                  Der Benutzername ist beliebig, das Token ist das Passwort. Ersetzen Sie <code className="font-mono">&lt;chart&gt;</code> und <code className="font-mono">&lt;version&gt;</code> durch Ihre Werte.
                </p>
              </div>
            ) : loading ? (
              <p role="status" className="py-6 text-center text-sm text-muted-foreground">Service Accounts werden geladen …</p>
            ) : (
              <>
                <ul className="divide-y overflow-hidden rounded-xl border">
                  {accounts.length ? (
                    accounts.map((account) => {
                      const status = accountStatus(account);
                      const expires = formatDate(account.expiresAt);
                      const lastUsed = formatDate(account.lastUsedAt);
                      return (
                        <li key={account.id} className="flex flex-wrap items-center gap-3 px-4 py-3">
                          <Bot className="size-4 shrink-0 text-muted-foreground" />
                          <span className="flex min-w-0 flex-1 flex-col gap-0.5">
                            <span className="flex flex-wrap items-center gap-2">
                              <span className="break-all text-sm font-medium">{account.name}</span>
                              <Badge size="sm" variant={account.access === "push" ? "info" : "secondary"}>{account.access === "push" ? "push" : "pull"}</Badge>
                              <Badge size="sm" variant={status.variant}>{status.label}</Badge>
                            </span>
                            <span className="flex flex-wrap gap-x-3 text-xs text-muted-foreground">
                              <code className="font-mono">{account.tokenPrefix}…</code>
                              <span>{expires ? `gültig bis ${expires}` : "ohne Ablauf"}</span>
                              <span>{lastUsed ? `zuletzt genutzt ${lastUsed}` : "noch nicht genutzt"}</span>
                            </span>
                          </span>
                          <div className="flex items-center gap-1">
                            <Switch
                              checked={!account.disabled}
                              disabled={saving}
                              label={`${account.name} aktiv`}
                              onCheckedChange={(enabled) => void mutate(async () => { await request(`${base}/${account.id}`, "PATCH", { disabled: !enabled }); })}
                            />
                            <Tooltip>
                              <Tooltip.Trigger render={<Button variant="ghost" size="icon-sm" disabled={saving} aria-label={`Token von ${account.name} erneuern`} onClick={() => setConfirm({ kind: "rotate", account })} />}>
                                <RefreshCw />
                              </Tooltip.Trigger>
                              <Tooltip.Content>Token erneuern</Tooltip.Content>
                            </Tooltip>
                            <Tooltip>
                              <Tooltip.Trigger render={<Button variant="ghost" size="icon-sm" disabled={saving} aria-label={`${account.name} löschen`} onClick={() => setConfirm({ kind: "delete", account })} />}>
                                <Trash2 />
                              </Tooltip.Trigger>
                              <Tooltip.Content>Löschen</Tooltip.Content>
                            </Tooltip>
                          </div>
                        </li>
                      );
                    })
                  ) : (
                    <li className="px-4 py-5 text-sm text-muted-foreground">Noch kein Service Account. Legen Sie einen für Ihre Pipeline oder Ihr Deployment-Werkzeug an.</li>
                  )}
                </ul>
                <form
                  className="flex flex-col gap-3"
                  onSubmit={(event) => {
                    event.preventDefault();
                    void mutate(async () => {
                      const result = await request<Issued>(base, "POST", { name: name.trim(), access, expiresInDays: Number(expiry) });
                      setIssued(result);
                      setName("");
                    });
                  }}
                >
                  <div className="grid items-end gap-3 sm:grid-cols-[minmax(0,1fr)_14rem_9rem]">
                    <Field>
                      <Field.Label required>Name</Field.Label>
                      <Input required value={name} maxLength={64} placeholder="gitlab-ci" onChange={(event) => setName(event.target.value)} />
                    </Field>
                    <Field>
                      <Field.Label>Zugriff</Field.Label>
                      <Select items={ACCESS_ITEMS} value={access} onValueChange={(value) => setAccess(value === "pull" ? "pull" : "push")}>
                        <Select.Trigger className="w-full"><Select.Value /></Select.Trigger>
                        <Select.Content>{ACCESS_ITEMS.map((item) => <Select.Item key={item.value} value={item.value}>{item.label}</Select.Item>)}</Select.Content>
                      </Select>
                    </Field>
                    <Field>
                      <Field.Label>Gültigkeit</Field.Label>
                      <Select items={EXPIRY_ITEMS} value={expiry} onValueChange={(value) => setExpiry(String(value ?? "365"))}>
                        <Select.Trigger className="w-full"><Select.Value /></Select.Trigger>
                        <Select.Content>{EXPIRY_ITEMS.map((item) => <Select.Item key={item.value} value={item.value}>{item.label}</Select.Item>)}</Select.Content>
                      </Select>
                    </Field>
                  </div>
                  <Button type="submit" className="self-start" loading={saving} disabled={!name.trim()}>
                    <Plus />
                    Service Account anlegen
                  </Button>
                </form>
                <p className="flex gap-2 rounded-xl bg-muted/50 px-4 py-3 text-xs text-muted-foreground">
                  <KeyRound className="size-4 shrink-0" />
                  <span>
                    Das Token ist das Passwort für <code className="font-mono">helm registry login</code> und <code className="font-mono">helm repo add</code>; der Benutzername ist beliebig.
                    Service Accounts sehen die Charts dieses Spaces und öffentliche Charts. Veröffentlichen können sie nur unter <code className="break-all font-mono">{ociUrl}</code>.
                  </span>
                </p>
              </>
            )}
          </Dialog.Body>
          <Dialog.Footer>
            {issued ? (
              <Button variant="secondary" onClick={() => setIssued(null)}>Zur Übersicht</Button>
            ) : (
              <Dialog.Close render={<Button variant="secondary" disabled={saving} />}>Fertig</Dialog.Close>
            )}
          </Dialog.Footer>
        </Dialog.Content>
      </Dialog>
      <ConfirmDialog
        isOpen={!!confirm}
        isDanger
        isLoading={saving}
        onOpenChange={(open) => { if (!open) setConfirm(null); }}
        title={confirm?.kind === "rotate" ? "Token erneuern?" : "Service Account löschen?"}
        description={confirm?.kind === "rotate"
          ? `Das bisherige Token von „${confirm.account.name}“ funktioniert sofort nicht mehr. Hinterlegen Sie das neue Token in Ihrer Pipeline.`
          : `„${confirm?.account.name ?? ""}“ wird gelöscht. Pipelines und Deployments, die das Token nutzen, verlieren sofort den Zugriff.`}
        confirmLabel={confirm?.kind === "rotate" ? "Erneuern" : "Löschen"}
        onConfirm={() => {
          const current = confirm;
          if (!current) return;
          void mutate(async () => {
            if (current.kind === "rotate") {
              setIssued(await request<Issued>(`${base}/${current.account.id}/rotate`, "POST", { expiresInDays: current.account.expiresAt ? 365 : 0 }));
            } else {
              await request(`${base}/${current.account.id}`, "DELETE");
              if (issued?.serviceAccount.id === current.account.id) setIssued(null);
            }
            setConfirm(null);
          });
        }}
      />
    </>
  );
}
