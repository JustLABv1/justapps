"use client";

import { RegistryChartsPanel } from "@/components/RegistryChartsPanel";
import { CodeBlock } from "@/components/CodeBlock";
import { ConfirmDialog } from "@/components/ConfirmDialog";
import { Alert } from "@/components/panelui/alert";
import { Badge, type BadgeVariant } from "@/components/panelui/badge";
import { Button } from "@/components/panelui/button";
import { Dialog } from "@/components/panelui/dialog";
import { Field } from "@/components/panelui/field";
import { Input } from "@/components/panelui/input";
import { Menu } from "@/components/panelui/menu";
import { Spinner } from "@/components/panelui/spinner";
import { Switch } from "@/components/panelui/switch";
import { Table } from "@/components/panelui/table";
import { formatBytes, type HelmAppState, type HelmChart, type HelmChartInput, helmApi, helmInstallCommands, helmOCICommands } from "@/lib/helm";
import { toast } from "@/lib/toast";
import { CloudDownload, FileArchive, FolderGit2, Globe, Pencil, Plus, RefreshCw, Trash2, Upload } from "lucide-react";
import { useCallback, useEffect, useRef, useState } from "react";
import { EditorCard, SettingRow } from "./shared";

const STATUS: Record<string, { label: string; variant: BadgeVariant }> = {
  refreshing: { label: "Wird aktualisiert", variant: "secondary" },
  success: { label: "Aktuell", variant: "success" },
  warning: { label: "Mit Hinweisen", variant: "warning" },
  error: { label: "Fehlgeschlagen", variant: "destructive" },
  never: { label: "Noch nicht gelesen", variant: "secondary" },
};

const SOURCE_LABEL: Record<HelmChart["source"], string> = {
  upload: "Hochgeladen",
  git: "Aus dem Repository",
  upstream: "Upstream",
};

type DialogState =
  | { kind: "upload"; chart?: HelmChart }
  | { kind: "rename"; chart: HelmChart }
  | { kind: "git"; chart?: HelmChart }
  | { kind: "upstream"; chart?: HelmChart };

const formatDate = (value?: string) => (value ? new Date(value).toLocaleString("de-DE", { dateStyle: "medium", timeStyle: "short" }) : "–");

function sourceDetail(chart: HelmChart) {
  switch (chart.source) {
    case "git":
      return <>Verzeichnis <code className="font-mono">{chart.gitPath}</code>, wird bei jeder Repository-Synchronisation neu gepackt.</>;
    case "upstream":
      return (
        <>
          <code className="font-mono break-all">{chart.upstreamRef}{chart.upstreamChart ? ` · ${chart.upstreamChart}` : ""}</code>
          {chart.versionConstraint ? <> · Versionen {chart.versionConstraint}</> : null}
          {". "}Pakete werden beim ersten Abruf geladen und zwischengespeichert.
        </>
      );
    default:
      return <>Neue Versionen als gepacktes Chart (<code className="font-mono">helm package</code>) hochladen.</>;
  }
}

/** Charts the app publishes through the JustApps Helm repository. Changes are saved immediately, not with „Speichern“. */
export function HelmChartsSection({ appId }: { appId: string }) {
  const [state, setState] = useState<HelmAppState | null>(null);
  const [loadError, setLoadError] = useState<string | null>(null);
  const [linking, setLinking] = useState(false);
  const [dialog, setDialog] = useState<DialogState | null>(null);
  const [working, setWorking] = useState<string | null>(null);
  const [confirm, setConfirm] = useState<{ title: string; description: string; run: () => Promise<HelmAppState> } | null>(null);

  const load = useCallback(() => {
    helmApi.get(appId).then(setState).catch((error: Error) => setLoadError(error.message));
  }, [appId]);
  useEffect(load, [load]);

  const refreshing = state?.charts.some((chart) => chart.lastRefreshStatus === "refreshing") ?? false;
  useEffect(() => {
    if (!refreshing) return;
    let stopped = false;
    let timer: ReturnType<typeof setTimeout>;
    const poll = async () => {
      try {
        const next = await helmApi.get(appId);
        if (!stopped) setState(next);
      } catch {
        // Retry transient polling failures without hiding the saved chart.
      }
      if (!stopped) timer = setTimeout(poll, 2000);
    };
    timer = setTimeout(poll, 2000);
    return () => { stopped = true; clearTimeout(timer); };
  }, [appId, refreshing]);

  const run = async (key: string, action: () => Promise<HelmAppState>, success?: string) => {
    setWorking(key);
    try {
      setState(await action());
      if (success) toast.success(success);
    } catch (error) {
      toast.danger((error as Error).message);
    } finally {
      setWorking(null);
    }
  };

  if (loadError) {
    return (
      <Alert tone="destructive">
        <Alert.Icon />
        <Alert.Title>Helm-Charts konnten nicht geladen werden</Alert.Title>
        <Alert.Description>{loadError}</Alert.Description>
      </Alert>
    );
  }
  if (!state) {
    return (
      <EditorCard title="Helm-Charts">
        <div className="flex items-center gap-3 text-sm text-muted-foreground">
          <Spinner label="Helm-Charts werden geladen" />
          Helm-Charts werden geladen …
        </div>
      </EditorCard>
    );
  }
  if (!state.enabled) {
    return (
      <Alert tone="info">
        <Alert.Icon />
        <Alert.Title>Das Helm-Repository ist deaktiviert</Alert.Title>
        <Alert.Description>Eine Administratorin oder ein Administrator kann es unter Verwaltung › Integrationen › Helm einschalten.</Alert.Description>
      </Alert>
    );
  }

  const firstChart = state.charts[0];
  const commands = firstChart
    ? helmInstallCommands({ repoUrl: state.repoUrl, repoName: "justapps", chart: firstChart.name, release: appId, requiresAuth: state.requiresAuth })
    : null;

  return (
    <>
      <EditorCard
        title="Helm-Charts"
        description="JustApps stellt die Charts dieser App als Helm-Repository bereit. Änderungen hier werden sofort gespeichert."
        action={state.canManage ? (
          <Menu>
            <Menu.Trigger render={<Button size="sm" />}>
              <Plus />
              Chart hinzufügen
            </Menu.Trigger>
            <Menu.Content>
              <Menu.Item onClick={() => setLinking(true)}>
                <CloudDownload />
                Vorhandenes Chart verknüpfen
              </Menu.Item>
              <Menu.Item onClick={() => setDialog({ kind: "upload" })}>
                <Upload />
                Paket hochladen
              </Menu.Item>
              <Menu.Item onClick={() => setDialog({ kind: "git" })}>
                <FolderGit2 />
                Aus dem verknüpften Repository
              </Menu.Item>
              <Menu.Item onClick={() => setDialog({ kind: "upstream" })}>
                <Globe />
                Upstream-Chart (OCI oder Helm-Repository)
              </Menu.Item>
            </Menu.Content>
          </Menu>
        ) : undefined}
      >
        {state.charts.length === 0 ? (
          <p className="text-sm text-muted-foreground">
            Noch kein Chart. Laden Sie ein Paket hoch, verweisen Sie auf ein Chart-Verzeichnis im verknüpften Repository oder auf ein vorhandenes Chart, etwa auf ghcr.io.
          </p>
        ) : commands && (
          <div className="flex flex-col gap-3">
            <CodeBlock code={commands.repo} label="Repository hinzufügen" filename="Terminal" language="bash" />
            <p className="text-sm text-muted-foreground">
              Nur die Charts dieser App: <code className="font-mono break-all">{state.appRepoUrl}</code>.
              {state.requiresAuth && " Für den Zugriff ist ein persönliches Zugriffstoken (Profil › Tokens) als Passwort nötig."}
            </p>
          </div>
        )}
      </EditorCard>

      {state.canManage && state.ociRepoUrl && (
        <EditorCard title="Charts mit Helm push veröffentlichen" description="Melden Sie sich mit Ihrem JustApps-Zugriffstoken als Passwort an. Helm ergänzt Chart-Name und Version aus dem Paket.">
          <div className="flex flex-col gap-3">
            <CodeBlock code={helmOCICommands(state.ociRepoUrl).login} label="An der Registry anmelden" filename="Terminal" language="bash" />
            <CodeBlock code={helmOCICommands(state.ociRepoUrl).push} label="Chart veröffentlichen" filename="Terminal" language="bash" />
          </div>
        </EditorCard>
      )}

      {state.charts.map((chart) => {
        const status = STATUS[chart.lastRefreshStatus] || STATUS.never;
        const chartCanManage = state.canManage && chart.canManage !== false;
        const removable = chart.source !== "upstream";
        return (
          <EditorCard
            key={chart.id}
            title={chart.name}
            description={<>{SOURCE_LABEL[chart.source]} · {sourceDetail(chart)}</>}
            action={<Badge variant={status.variant} dot>{status.label}</Badge>}
            footer={chartCanManage ? (
              <div className="flex w-full flex-wrap items-center gap-2">
                {chart.source === "upload" ? (chart.ociRepository ? null : (
                  <Button variant="outline" size="sm" onClick={() => setDialog({ kind: "upload", chart })}>
                    <Upload />
                    Neue Version hochladen
                  </Button>
                )) : (
                  <Button variant="outline" size="sm" loading={working === `refresh:${chart.id}` || chart.lastRefreshStatus === "refreshing"} disabled={!!working || chart.lastRefreshStatus === "refreshing"} onClick={() => run(`refresh:${chart.id}`, () => helmApi.refresh(appId, chart.id), "Chart-Abgleich gestartet.")}>
                    <RefreshCw />
                    {chart.source === "git" ? "Jetzt neu packen" : "Versionen abgleichen"}
                  </Button>
                )}
                <Button variant="ghost" size="sm" onClick={() => setDialog(chart.source === "upload" ? { kind: "rename", chart } : { kind: chart.source, chart })}>
                  <Pencil />
                  Bearbeiten
                </Button>
                <Button
                  variant="ghost"
                  size="sm"
                  className="ms-auto text-destructive"
                  disabled={!!working}
                  onClick={() => setConfirm({
                    title: chart.ociRepository ? `Verknüpfung von „${chart.name}“ lösen?` : `Chart „${chart.name}“ löschen?`,
                    description: chart.ociRepository ? "Das Chart bleibt unter seiner OCI-Adresse erhalten und wird wieder privat unter Profil → Helm-Charts aufgeführt." : "Alle Versionen werden aus dem JustApps-Repository entfernt. Installationen, die das Chart beziehen, können es danach nicht mehr laden.",
                    run: () => helmApi.remove(appId, chart.id),
                  })}
                >
                  <Trash2 />
                  {chart.ociRepository ? "Verknüpfung lösen" : "Chart löschen"}
                </Button>
              </div>
            ) : undefined}
          >
            {chartCanManage && chart.ociRepository && state.ociRepoUrl && (
              <CodeBlock code={helmOCICommands(state.ociRepoUrl, chart).push} label="Neue Version über den ursprünglichen OCI-Pfad veröffentlichen" filename="Terminal" language="bash" />
            )}
            {state.ociRepoUrl && helmOCICommands(state.ociRepoUrl, chart).pull && (
              <CodeBlock code={helmOCICommands(state.ociRepoUrl, chart).pull!} label="Chart über OCI herunterladen" filename="Terminal" language="bash" />
            )}
            {chart.lastRefreshError && (
              <Alert variant="plain" tone="destructive">
                <Alert.Icon />
                <Alert.Title>Letzter Abgleich fehlgeschlagen</Alert.Title>
                <Alert.Description className="break-words">{chart.lastRefreshError}</Alert.Description>
              </Alert>
            )}
            {chart.lastRefreshWarnings.length > 0 && (
              <Alert variant="plain" tone="warning">
                <Alert.Icon />
                <Alert.Title>Hinweise</Alert.Title>
                <Alert.Details label={`${chart.lastRefreshWarnings.length} Hinweise anzeigen`}>
                  {chart.lastRefreshWarnings.map((warning) => <Alert.Item key={warning}>{warning}</Alert.Item>)}
                </Alert.Details>
              </Alert>
            )}
            {chart.sourceName && chart.sourceName !== chart.name && (
              <p className="text-sm text-muted-foreground">
                Im Chart heißt es <code className="font-mono">{chart.sourceName}</code>; in JustApps wird es als <code className="font-mono">{chart.name}</code> angeboten.
              </p>
            )}
            {chart.versions.length === 0 ? (
              <p className="text-sm text-muted-foreground">Noch keine Version.</p>
            ) : (
              <Table>
                <Table.Header>
                  <Table.Row>
                    <Table.Head>Version</Table.Head>
                    <Table.Head>App-Version</Table.Head>
                    <Table.Head>Veröffentlicht</Table.Head>
                    <Table.Head align="end">Größe</Table.Head>
                    {chartCanManage && removable && <Table.Head align="end"><span className="sr-only">Aktionen</span></Table.Head>}
                  </Table.Row>
                </Table.Header>
                <Table.Body>
                  {chart.versions.slice(0, 25).map((version) => (
                    <Table.Row key={version.version}>
                      <Table.Cell>
                        <span className="font-mono">{version.version}</span>
                        {version.warnings.length > 0 && (
                          <Badge variant="warning" size="sm" className="ms-2" title={version.warnings.join("\n")}>Hinweis</Badge>
                        )}
                        {chart.source === "upstream" && !version.cached && (
                          <span className="ms-2 inline-flex items-center gap-1 text-xs text-muted-foreground" title="Wird beim ersten Abruf von Upstream geladen">
                            <CloudDownload className="size-3.5" />
                            Upstream
                          </span>
                        )}
                      </Table.Cell>
                      <Table.Cell className="font-mono text-muted-foreground">{version.appVersion || "–"}</Table.Cell>
                      <Table.Cell className="text-muted-foreground">{formatDate(version.createdAt)}</Table.Cell>
                      <Table.Cell align="end" className="tabular-nums text-muted-foreground">{formatBytes(version.sizeBytes)}</Table.Cell>
                      {chartCanManage && removable && (
                        <Table.Cell align="end">
                          <Button
                            variant="ghost"
                            size="icon-sm"
                            aria-label={`Version ${version.version} löschen`}
                            disabled={!!working}
                            onClick={() => setConfirm({
                              title: `Version ${version.version} löschen?`,
                              description: `Die Version wird aus dem Repository entfernt.${chart.source === "git" ? " Bei der nächsten Synchronisation wird sie neu gepackt, solange sie im Repository steht." : ""}`,
                              run: () => helmApi.removeVersion(appId, chart.id, version.version),
                            })}
                          >
                            <Trash2 />
                          </Button>
                        </Table.Cell>
                      )}
                    </Table.Row>
                  ))}
                </Table.Body>
              </Table>
            )}
            {chart.versions.length > 25 && <p className="text-sm text-muted-foreground">Die 25 neuesten von {chart.versions.length} Versionen.</p>}
          </EditorCard>
        );
      })}

      {linking && (
        <Dialog open onOpenChange={(open) => !open && setLinking(false)}>
          <Dialog.Content size="lg">
            <Dialog.Header title="Chart mit dieser App verknüpfen" description="Die OCI-Adresse bleibt erhalten. Nach dem Verknüpfen gelten die Sichtbarkeitsregeln dieser App." />
            <Dialog.Body>
              <RegistryChartsPanel onLink={async (chartId) => {
                setState(await helmApi.link(appId, chartId));
                setLinking(false);
                toast.success("Chart verknüpft.");
              }} />
            </Dialog.Body>
          </Dialog.Content>
        </Dialog>
      )}
      {dialog && (
        <ChartDialog
          state={state}
          dialog={dialog}
          onClose={() => setDialog(null)}
          onSubmit={async (action) => {
            try {
              setState(await action);
              setDialog(null);
              toast.success("Chart gespeichert.");
            } catch (error) {
              toast.danger((error as Error).message);
            }
          }}
          appId={appId}
        />
      )}

      <ConfirmDialog
        isOpen={!!confirm}
        onOpenChange={(open) => !open && setConfirm(null)}
        title={confirm?.title || ""}
        description={confirm?.description || ""}
        confirmLabel="Löschen"
        isDanger
        isLoading={working === "confirm"}
        onConfirm={async () => {
          if (!confirm) return;
          await run("confirm", confirm.run, "Gelöscht.");
          setConfirm(null);
        }}
      />
    </>
  );
}

function ChartDialog({
  appId,
  state,
  dialog,
  onClose,
  onSubmit,
}: {
  appId: string;
  state: HelmAppState;
  dialog: DialogState;
  onClose: () => void;
  onSubmit: (action: Promise<HelmAppState>) => Promise<void>;
}) {
  const chart = dialog.chart;
  const [form, setForm] = useState<HelmChartInput>(() => ({
    name: chart?.name || "",
    gitPath: chart?.gitPath || "",
    upstreamRef: chart?.upstreamRef || "",
    upstreamChart: chart?.upstreamChart || "",
    upstreamUsername: chart?.upstreamUsername || "",
    upstreamPassword: "",
    clearPassword: false,
    versionConstraint: chart?.versionConstraint || "",
    includePrerelease: chart?.includePrerelease || false,
    useProxy: chart?.useProxy ?? true,
  }));
  const [file, setFile] = useState<File | null>(null);
  const [saving, setSaving] = useState(false);
  const fileInput = useRef<HTMLInputElement>(null);
  const set = (patch: Partial<HelmChartInput>) => setForm((previous) => ({ ...previous, ...patch }));
  const isHttpUpstream = /^https?:\/\//.test(form.upstreamRef?.trim() || "");

  const title = dialog.kind === "upload"
    ? chart ? `Neue Version von ${chart.name}` : "Chart-Paket hochladen"
    : dialog.kind === "rename"
      ? `${chart?.name} umbenennen`
    : dialog.kind === "git"
      ? chart ? "Chart aus dem Repository bearbeiten" : "Chart aus dem Repository"
      : chart ? "Upstream-Chart bearbeiten" : "Upstream-Chart";

  const submit = async () => {
    setSaving(true);
    try {
      if (dialog.kind === "upload") {
        if (!file) return;
        await onSubmit(helmApi.upload(appId, file, chart ? undefined : form.name));
        return;
      }
      if (dialog.kind === "rename") {
        await onSubmit(helmApi.update(appId, dialog.chart.id, { name: form.name }));
        return;
      }
      const input: HelmChartInput = dialog.kind === "git"
        ? { source: "git", name: form.name, gitPath: form.gitPath }
        : { ...form, source: "upstream", gitPath: undefined };
      await onSubmit(chart ? helmApi.update(appId, chart.id, input) : helmApi.create(appId, input));
    } finally {
      setSaving(false);
    }
  };

  const canSubmit = dialog.kind === "upload" ? !!file : dialog.kind === "rename" ? !!form.name?.trim() && form.name.trim() !== chart?.name : dialog.kind === "git" ? !!form.gitPath?.trim() && state.gitLinked : !!form.upstreamRef?.trim() && (!isHttpUpstream || !!form.upstreamChart?.trim());

  return (
    <Dialog open onOpenChange={(open) => !open && !saving && onClose()} dismissible={!saving}>
      <Dialog.Content size="md">
        <Dialog.Header
          title={title}
          description={dialog.kind === "upload"
            ? "Ein mit `helm package` erzeugtes .tgz. Abhängigkeiten müssen enthalten sein (`helm dependency build`)."
            : dialog.kind === "rename"
              ? "Der neue Name gilt sofort. Wer das Chart unter dem alten Namen bezieht, muss den Namen anpassen."
            : dialog.kind === "git"
              ? "JustApps packt das Verzeichnis bei jeder Synchronisation des verknüpften Repositorys. Fehlende Abhängigkeiten werden heruntergeladen."
              : "JustApps liest die verfügbaren Versionen und lädt ein Paket beim ersten Abruf über den konfigurierten Proxy."}
        />
        <Dialog.Body className="flex flex-col gap-5">
          {dialog.kind === "upload" && (
            <Field>
              <Field.Label>Chart-Paket</Field.Label>
              <input
                ref={fileInput}
                type="file"
                accept=".tgz,.tar.gz,application/gzip"
                className="hidden"
                onChange={(event) => setFile(event.target.files?.[0] || null)}
              />
              <div className="flex flex-wrap items-center gap-3">
                <Button variant="outline" size="sm" onClick={() => fileInput.current?.click()}>
                  <FileArchive />
                  Datei wählen
                </Button>
                <span className="truncate text-sm text-muted-foreground">{file ? `${file.name} (${formatBytes(file.size)})` : "Keine Datei gewählt"}</span>
              </div>
            </Field>
          )}

          {dialog.kind === "git" && (
            <>
              {!state.gitLinked && (
                <Alert variant="plain" tone="warning">
                  <Alert.Icon />
                  <Alert.Title>Verknüpfen Sie zuerst ein Repository (Abschnitt „Repository“).</Alert.Title>
                </Alert>
              )}
              <Field>
                <Field.Label>Chart-Verzeichnis im Repository</Field.Label>
                <Input className="font-mono" value={form.gitPath} onChange={(event) => set({ gitPath: event.target.value })} placeholder="deploy/helm/meine-app" />
                <Field.Description>Das Verzeichnis mit der Chart.yaml. Branch und Repository kommen aus der Verknüpfung.</Field.Description>
              </Field>
            </>
          )}

          {dialog.kind === "upstream" && (
            <>
              <Field>
                <Field.Label>Upstream-Referenz</Field.Label>
                <Input className="font-mono" value={form.upstreamRef} onChange={(event) => set({ upstreamRef: event.target.value })} placeholder="oci://ghcr.io/organisation/charts/app" />
                <Field.Description>Eine OCI-Referenz ohne Tag oder die URL eines klassischen Helm-Repositorys.</Field.Description>
              </Field>
              {isHttpUpstream && (
                <Field>
                  <Field.Label>Chart-Name im Repository</Field.Label>
                  <Input className="font-mono" value={form.upstreamChart} onChange={(event) => set({ upstreamChart: event.target.value })} placeholder="app" />
                </Field>
              )}
              <Field>
                <Field.Label optional>Versionen</Field.Label>
                <Input className="font-mono" value={form.versionConstraint} onChange={(event) => set({ versionConstraint: event.target.value })} placeholder=">=2.0.0" />
                <Field.Description>SemVer-Einschränkung, etwa <code className="font-mono">~1.4</code> oder <code className="font-mono">&gt;=2.0.0 &lt;3</code>. Leer übernimmt alle.</Field.Description>
              </Field>
              <SettingRow
                title="Vorabversionen einschließen"
                description="Zum Beispiel 2.0.0-rc.1."
                control={<Switch label="Vorabversionen einschließen" checked={!!form.includePrerelease} onCheckedChange={(includePrerelease) => set({ includePrerelease })} />}
              />
              <SettingRow
                title="Über den Proxy laden"
                description="Nutzt den in der Verwaltung hinterlegten HTTP(S)-Proxy."
                control={<Switch label="Über den Proxy laden" checked={!!form.useProxy} onCheckedChange={(useProxy) => set({ useProxy })} />}
              />
              <div className="grid gap-5 sm:grid-cols-2">
                <Field>
                  <Field.Label optional>Benutzername</Field.Label>
                  <Input value={form.upstreamUsername} onChange={(event) => set({ upstreamUsername: event.target.value })} autoComplete="off" />
                </Field>
                <Field>
                  <Field.Label optional>Passwort oder Token</Field.Label>
                  <Input
                    type="password"
                    value={form.upstreamPassword}
                    onChange={(event) => set({ upstreamPassword: event.target.value, clearPassword: false })}
                    placeholder={chart?.passwordConfigured && !form.clearPassword ? "Gespeichert – leer lassen zum Behalten" : ""}
                    autoComplete="new-password"
                  />
                </Field>
              </div>
              {chart?.passwordConfigured && !form.clearPassword && (
                <Button variant="ghost" size="sm" className="self-start" onClick={() => set({ clearPassword: true, upstreamPassword: "" })}>
                  Gespeichertes Passwort entfernen
                </Button>
              )}
            </>
          )}

          {!(dialog.kind === "upload" && chart) && (
            <Field>
              <Field.Label optional>Name in JustApps</Field.Label>
              <Input className="font-mono" value={form.name} onChange={(event) => set({ name: event.target.value })} placeholder={dialog.kind === "upload" ? "Name aus der Chart.yaml" : "wird aus der Quelle übernommen"} />
              <Field.Description>Chart-Namen sind in JustApps eindeutig. Ein abweichender Name hilft, wenn der Name schon vergeben ist.</Field.Description>
            </Field>
          )}
        </Dialog.Body>
        <Dialog.Footer>
          <Dialog.Close render={<Button variant="secondary" disabled={saving} />}>Abbrechen</Dialog.Close>
          <Button loading={saving} disabled={!canSubmit} onClick={() => void submit()}>
            {dialog.kind === "upload" ? "Hochladen" : chart ? "Speichern" : "Hinzufügen"}
          </Button>
        </Dialog.Footer>
      </Dialog.Content>
    </Dialog>
  );
}
