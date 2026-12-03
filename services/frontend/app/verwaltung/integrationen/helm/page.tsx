'use client';

import { CodeBlock } from '@/components/CodeBlock';
import { Alert } from '@/components/panelui/alert';
import { Badge } from '@/components/panelui/badge';
import { Button } from '@/components/panelui/button';
import { Card } from '@/components/panelui/card';
import { Field } from '@/components/panelui/field';
import { Input } from '@/components/panelui/input';
import { Switch } from '@/components/panelui/switch';
import { type HelmSettings, helmApi } from '@/lib/helm';
import { toast } from '@/lib/toast';
import { Globe, Ship } from 'lucide-react';
import { useEffect, useState } from 'react';

function ToggleRow({ title, description, checked, onChange }: { title: string; description: string; checked: boolean; onChange: (value: boolean) => void }) {
  return (
    <div className="flex items-center justify-between gap-4 rounded-xl bg-muted/40 p-4">
      <div className="flex min-w-0 flex-col gap-0.5">
        <span className="text-sm font-medium">{title}</span>
        <span className="text-xs text-muted-foreground">{description}</span>
      </div>
      <Switch label={title} checked={checked} onCheckedChange={onChange} />
    </div>
  );
}

export default function HelmSettingsPage() {
  const [settings, setSettings] = useState<HelmSettings | null>(null);
  const [error, setError] = useState('');
  const [saving, setSaving] = useState(false);

  useEffect(() => {
    let active = true;
    helmApi.getSettings()
      .then((data) => active && setSettings(data))
      .catch((err: Error) => active && setError(err.message));
    return () => { active = false; };
  }, []);

  if (!settings) {
    return error ? (
      <Alert variant="plain" tone="destructive"><Alert.Icon /><Alert.Title>{error}</Alert.Title></Alert>
    ) : (
      <p role="status" className="py-16 text-center text-sm text-muted-foreground">Helm-Einstellungen werden geladen …</p>
    );
  }

  const patch = (next: Partial<HelmSettings>) => setSettings({ ...settings, ...next });
  const repoUrl = `${settings.publicBaseUrl || (typeof window !== 'undefined' ? window.location.origin : '')}/api/v1/helm`;
  const proxyConfigured = !!(settings.httpProxy || settings.httpsProxy);

  const save = async (event: React.FormEvent) => {
    event.preventDefault();
    setSaving(true);
    setError('');
    try {
      setSettings(await helmApi.saveSettings(settings));
      toast.success('Helm-Einstellungen gespeichert.');
    } catch (err) {
      setError(err instanceof Error ? err.message : 'Speichern fehlgeschlagen.');
    } finally {
      setSaving(false);
    }
  };

  return (
    <form onSubmit={(event) => void save(event)} className="flex flex-col gap-6">
      <header className="flex flex-col gap-1.5">
        <h1 className="text-2xl font-semibold tracking-tight sm:text-3xl">Helm-Repository</h1>
        <p className="max-w-2xl text-pretty text-muted-foreground">
          JustApps stellt die Helm-Charts der Apps als Chart-Repository bereit: hochgeladen, aus dem verknüpften Repository gepackt oder von einer Upstream-Quelle wie ghcr.io gespiegelt.
        </p>
      </header>

      {error && (
        <Alert variant="plain" tone="destructive">
          <Alert.Icon />
          <Alert.Title>{error}</Alert.Title>
        </Alert>
      )}

      <Card className="@container">
        <Card.Header>
          <Card.Title className="flex items-center gap-2">
            <Ship className="size-4 text-muted-foreground" />
            Repository
            <Badge variant={settings.enabled ? 'success' : 'secondary'} size="sm">{settings.enabled ? 'Aktiv' : 'Aus'}</Badge>
          </Card.Title>
          <Card.Description>Apps im Katalog sind ohne Anmeldung abrufbar, sofern der Katalog keine Anmeldung verlangt. Für alles andere dient ein persönliches Zugriffstoken als Passwort.</Card.Description>
        </Card.Header>
        <Card.Content className="flex flex-col gap-4">
          <ToggleRow title="Helm-Repository aktivieren" description="Ausgeschaltet liefert JustApps keine Charts aus und App-Verantwortliche können keine Charts pflegen." checked={settings.enabled} onChange={(enabled) => patch({ enabled })} />
          <CodeBlock code={`helm repo add justapps ${repoUrl}`} label="Repository hinzufügen" filename="Terminal" language="bash" />
          <div className="grid grid-cols-1 gap-4 @lg:grid-cols-[minmax(0,1fr)_10rem]">
            <Field>
              <Field.Label optional>Öffentliche Adresse</Field.Label>
              <Input className="font-mono text-sm" value={settings.publicBaseUrl} placeholder="https://apps.example.org" onChange={(event) => patch({ publicBaseUrl: event.target.value })} />
              <Field.Description>Für die Download-Adressen in der index.yaml. Leer übernimmt JustApps die Adresse aus der Anfrage.</Field.Description>
            </Field>
            <Field>
              <Field.Label>Max. Upload</Field.Label>
              <Input className="font-mono text-sm" inputMode="numeric" value={String(settings.maxUploadMb)} onChange={(event) => patch({ maxUploadMb: Number.parseInt(event.target.value, 10) || 0 })} />
              <Field.Description>MB je Chart-Paket</Field.Description>
            </Field>
          </div>
        </Card.Content>
      </Card>

      <Card className="@container">
        <Card.Header>
          <Card.Title className="flex items-center gap-2">
            <Globe className="size-4 text-muted-foreground" />
            Upstream-Quellen
            {proxyConfigured ? <Badge variant="info" size="sm">Proxy</Badge> : settings.environmentProxy ? <Badge variant="secondary" size="sm">Proxy aus Umgebung</Badge> : null}
          </Card.Title>
          <Card.Description>
            Upstream-Charts (OCI-Registries wie ghcr.io oder klassische Helm-Repositorys) werden über diesen Proxy gelesen und beim ersten Abruf zwischengespeichert. Einzelne Charts können den Proxy abschalten.
          </Card.Description>
        </Card.Header>
        <Card.Content className="flex flex-col gap-4">
          <div className="grid grid-cols-1 gap-4 @lg:grid-cols-2">
            <Field>
              <Field.Label optional>HTTPS-Proxy</Field.Label>
              <Input className="font-mono text-sm" value={settings.httpsProxy} placeholder="http://proxy.intern:3128" onChange={(event) => patch({ httpsProxy: event.target.value })} />
            </Field>
            <Field>
              <Field.Label optional>HTTP-Proxy</Field.Label>
              <Input className="font-mono text-sm" value={settings.httpProxy} placeholder="http://proxy.intern:3128" onChange={(event) => patch({ httpProxy: event.target.value })} />
            </Field>
            <Field className="@lg:col-span-2">
              <Field.Label optional>Ohne Proxy</Field.Label>
              <Input className="font-mono text-sm" value={settings.noProxy} placeholder=".intern,10.0.0.0/8" onChange={(event) => patch({ noProxy: event.target.value })} />
              <Field.Description>
                Kommagetrennte Hosts, Domains oder Netze. Sind beide Proxy-Felder leer, gelten HTTP_PROXY, HTTPS_PROXY und NO_PROXY aus der Umgebung des Backends.
              </Field.Description>
            </Field>
            <Field>
              <Field.Label>Abgleich alle</Field.Label>
              <Input className="font-mono text-sm" inputMode="numeric" value={String(settings.upstreamRefreshMinutes)} onChange={(event) => patch({ upstreamRefreshMinutes: Number.parseInt(event.target.value, 10) || 0 })} />
              <Field.Description>Minuten. 0 schaltet den automatischen Abgleich der Versionslisten ab.</Field.Description>
            </Field>
          </div>
          <ToggleRow
            title="Private Netze erlauben"
            description="Erlaubt Upstream-Adressen in privaten Netzen (10.x, 172.16–31.x, 192.168.x), etwa eine interne Registry. Loopback und Link-Local bleiben gesperrt."
            checked={settings.allowPrivateNetworks}
            onChange={(allowPrivateNetworks) => patch({ allowPrivateNetworks })}
          />
        </Card.Content>
        <Card.Footer className="justify-end">
          <Button type="submit" loading={saving}>Speichern</Button>
        </Card.Footer>
      </Card>
    </form>
  );
}
