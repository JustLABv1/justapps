"use client";

import { useEffect, useId, useState } from "react";
import { CodeBlock } from "@/components/CodeBlock";
import { EditorCard } from "@/components/app-editor/shared";
import { Alert } from "@/components/panelui/alert";
import { Badge } from "@/components/panelui/badge";
import { Button } from "@/components/panelui/button";
import { Select } from "@/components/panelui/select";
import { FolderLock, UserRound } from "lucide-react";
import { Spinner } from "@/components/panelui/spinner";
import { Switch } from "@/components/panelui/switch";
import { helmApi, helmOCICommands, type RegistryChartsState } from "@/lib/helm";
import { toast } from "@/lib/toast";

const NO_SPACE = "00000000-0000-0000-0000-000000000000";

/** Personal and Space-owned charts can exist before an app does. */
export function RegistryChartsPanel({ onLink }: { onLink?: (id: string) => Promise<void> }) {
  const scopeId = useId();
  const [data, setData] = useState<RegistryChartsState | null>(null);
  const [spaces, setSpaces] = useState<Array<{ id: string; name: string }>>([]);
  const [space, setSpace] = useState<string | null>(null);
  const [error, setError] = useState<string | null>(null);
  const [busy, setBusy] = useState<string | null>(null);
  useEffect(() => {
    let active = true;
    Promise.all([helmApi.registryCharts(), helmApi.registrySpaces()]).then(([charts, options]) => {
      if (active) { setData(charts); setSpaces(options.filter((item) => item.accepted)); }
    }).catch((err: Error) => { if (active) setError(err.message); });
    return () => { active = false; };
  }, []);

  const action = async (id: string, perform: () => Promise<void>) => {
    setBusy(id);
    try { await perform(); } catch (err) { toast.danger((err as Error).message); } finally { setBusy(null); }
  };
  if (error) return <Alert tone="destructive"><Alert.Title>Charts konnten nicht geladen werden</Alert.Title><Alert.Description>{error}</Alert.Description></Alert>;
  if (!data) return <Spinner label="Charts werden geladen" />;
  const pushUrl = space ? `oci://${data.registryHost}/spaces/${space}/charts` : data.pushUrl;
  const commands = helmOCICommands(pushUrl);
  const scopeOptions = [
    { value: "personal", label: "Persönliche Charts" },
    ...spaces.map((item) => ({ value: item.id, label: item.name })),
  ];
  return (
    <div className="flex flex-col gap-5">
      {!onLink && (
        <EditorCard title="Charts ohne App veröffentlichen" description="Persönliche Charts starten privat. Space-Charts sind für akzeptierte Mitglieder zugänglich. Eine App kann später verknüpft werden.">
          <div className="flex flex-col gap-3">
            <div className="flex w-full max-w-sm flex-col gap-2 sm:w-80">
              <label htmlFor={scopeId} className="text-sm font-medium">Veröffentlichungsziel</label>
              <Select items={scopeOptions} value={space ?? "personal"} onValueChange={(value) => setSpace(!value || value === "personal" ? null : String(value))}>
                <Select.Trigger id={scopeId} className="w-full">
                  {space ? <FolderLock className="text-muted-foreground" /> : <UserRound className="text-muted-foreground" />}
                  <Select.Value />
                </Select.Trigger>
                <Select.Content alignItemWithTrigger={false}>
                  <Select.Item value="personal" icon={<UserRound />} description="Privat, öffentlich freigebbar">Persönliche Charts</Select.Item>
                  {spaces.length > 0 && (
                    <Select.Group>
                      <Select.GroupLabel>Private Spaces</Select.GroupLabel>
                      {spaces.map((item) => <Select.Item key={item.id} value={item.id} icon={<FolderLock />} description="Für Mitglieder des Spaces">{item.name}</Select.Item>)}
                    </Select.Group>
                  )}
                </Select.Content>
              </Select>
            </div>
            <CodeBlock code={commands.login} label="Anmelden" filename="Terminal" language="bash" />
            <CodeBlock code={commands.push} label="Chart veröffentlichen" filename="Terminal" language="bash" />
          </div>
        </EditorCard>
      )}
      {data.charts.length === 0 && <p className="text-sm text-muted-foreground">Keine Charts ohne App vorhanden. Neue Uploads erscheinen nach dem Neuladen dieser Seite.</p>}
      {data.charts.map((chart) => {
        const inSpace = !!chart.registrySpaceId && chart.registrySpaceId !== NO_SPACE;
        return (
          <EditorCard key={chart.id} title={chart.sourceName} description={inSpace ? "Space-Chart · nur für Mitglieder" : "Persönliches Chart"}
            action={<Badge variant={chart.registryPublic ? "success" : "secondary"}>{chart.registryPublic ? "Öffentlich" : "Privat"}</Badge>}>
            <div className="flex flex-col gap-3">
              <code className="break-all text-sm">oci://{data.registryHost}/{chart.ociRepository}</code>
              {!inSpace && <div className="flex items-center justify-between gap-4"><span className="text-sm">Öffentlich abrufbar</span><Switch checked={chart.registryPublic} disabled={!!busy} onCheckedChange={(value) => void action(chart.id, async () => {
                await helmApi.setRegistryVisibility(chart.id, value);
                setData((previous) => previous ? { ...previous, charts: previous.charts.map((item) => item.id === chart.id ? { ...item, registryPublic: value } : item) } : previous);
              })} label="Öffentlich abrufbar" /></div>}
              {onLink && <Button disabled={!!busy} loading={busy === chart.id} onClick={() => void action(chart.id, () => onLink(chart.id))}>Mit dieser App verknüpfen</Button>}
            </div>
          </EditorCard>
        );
      })}
    </div>
  );
}
