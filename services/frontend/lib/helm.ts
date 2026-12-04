import { fetchApi } from './api';

export type HelmSource = 'upload' | 'git' | 'upstream';

export interface HelmChartVersion {
  oci: boolean;
  version: string;
  appVersion: string;
  description: string;
  digest: string;
  sizeBytes: number;
  /** Stored in JustApps. Upstream versions are only fetched on first pull. */
  cached: boolean;
  warnings: string[];
  createdAt: string;
}

export interface HelmChart {
  canManage?: boolean;
  ociRepository?: string;
  registrySpaceId?: string;
  registryPublic: boolean;
  id: string;
  appId: string;
  /** Name in the JustApps index (may be an alias). */
  name: string;
  /** Name in the chart's own Chart.yaml. */
  sourceName: string;
  source: HelmSource;
  gitPath: string;
  upstreamRef: string;
  upstreamChart: string;
  upstreamUsername: string;
  passwordConfigured: boolean;
  versionConstraint: string;
  includePrerelease: boolean;
  useProxy: boolean;
  lastRefreshStatus: 'refreshing' | 'never' | 'success' | 'warning' | 'error';
  lastRefreshError: string;
  lastRefreshWarnings: string[];
  lastRefreshedAt?: string;
  versions: HelmChartVersion[];
}

export interface HelmAppState {
  enabled: boolean;
  repoUrl: string;
  appRepoUrl: string;
  ociRepoUrl: string;
  requiresAuth: boolean;
  canManage: boolean;
  gitLinked: boolean;
  charts: HelmChart[];
}

export interface HelmChartInput {
  source?: Exclude<HelmSource, 'upload'>;
  name?: string;
  gitPath?: string;
  upstreamRef?: string;
  upstreamChart?: string;
  upstreamUsername?: string;
  upstreamPassword?: string;
  clearPassword?: boolean;
  versionConstraint?: string;
  includePrerelease?: boolean;
  useProxy?: boolean;
}

export interface HelmSettings {
  enabled: boolean;
  publicBaseUrl: string;
  httpProxy: string;
  httpsProxy: string;
  noProxy: string;
  allowPrivateNetworks: boolean;
  maxUploadMb: number;
  upstreamRefreshMinutes: number;
  /** HTTP(S)_PROXY is set in the backend's environment. */
  environmentProxy?: boolean;
}

async function json<T>(response: Response): Promise<T> {
  const body = await response.json().catch(() => ({}));
  if (!response.ok) throw new Error(body.message || body.error || `Anfrage fehlgeschlagen (${response.status})`);
  return body as T;
}

const quiet = { suppressServerErrorReport: true, cache: 'no-store' as const };

export const helmApi = {
  registryCharts: () => fetchApi('/helm/registry-charts', quiet).then(json<RegistryChartsState>),
  registrySpaces: () => fetchApi('/spaces', quiet).then(json<Array<{ id: string; name: string; accepted: boolean }>>),
  setRegistryVisibility: (chartId: string, value: boolean) => fetchApi(`/helm/registry-charts/${chartId}`, { ...quiet, method: 'PATCH', body: JSON.stringify({ public: value }) }).then(json<{ public: boolean }>),
  link: (appId: string, chartId: string) => fetchApi(`/apps/${appId}/helm/link`, { ...quiet, method: 'POST', body: JSON.stringify({ chartId }) }).then(json<HelmAppState>),
  get: (appId: string) => fetchApi(`/apps/${appId}/helm`, quiet).then(json<HelmAppState>),
  upload: (appId: string, file: File, name?: string) => {
    const form = new FormData();
    form.append('file', file);
    if (name?.trim()) form.append('name', name.trim());
    return fetchApi(`/apps/${appId}/helm/upload`, { ...quiet, method: 'POST', body: form }).then(json<HelmAppState>);
  },
  create: (appId: string, input: HelmChartInput) =>
    fetchApi(`/apps/${appId}/helm/charts`, { ...quiet, method: 'POST', body: JSON.stringify(input) }).then(json<HelmAppState>),
  update: (appId: string, chartId: string, input: HelmChartInput) =>
    fetchApi(`/apps/${appId}/helm/charts/${chartId}`, { ...quiet, method: 'PUT', body: JSON.stringify(input) }).then(json<HelmAppState>),
  remove: (appId: string, chartId: string) =>
    fetchApi(`/apps/${appId}/helm/charts/${chartId}`, { ...quiet, method: 'DELETE' }).then(json<HelmAppState>),
  refresh: (appId: string, chartId: string) =>
    fetchApi(`/apps/${appId}/helm/charts/${chartId}/refresh`, { ...quiet, method: 'POST' }).then(json<HelmAppState>),
  removeVersion: (appId: string, chartId: string, version: string) =>
    fetchApi(`/apps/${appId}/helm/charts/${chartId}/versions/${encodeURIComponent(version)}`, { ...quiet, method: 'DELETE' }).then(json<HelmAppState>),
  getSettings: () => fetchApi('/settings/helm', quiet).then(json<HelmSettings>),
  saveSettings: (settings: HelmSettings) =>
    fetchApi('/settings/helm', { ...quiet, method: 'PUT', body: JSON.stringify(settings) }).then(json<HelmSettings>),
};

/** The commands a user runs to install a chart from JustApps. */
export function helmInstallCommands(options: { repoUrl: string; repoName: string; chart: string; release: string; version?: string; requiresAuth: boolean; withValues?: boolean }) {
  const auth = options.requiresAuth ? ' --username <benutzername> --password <zugriffstoken>' : '';
  const version = options.version ? ` --version ${options.version}` : '';
  return {
    repo: `helm repo add ${options.repoName} ${options.repoUrl}${auth}\nhelm repo update ${options.repoName}`,
    install: `helm install ${options.release} ${options.repoName}/${options.chart}${version}${options.withValues ? ' -f values.yaml' : ''}`,
    pull: `helm pull ${options.repoName}/${options.chart}${version}`,
  };
}

export function formatBytes(bytes: number) {
  if (!bytes) return '–';
  if (bytes < 1024) return `${bytes} B`;
  if (bytes < 1024 * 1024) return `${(bytes / 1024).toFixed(1).replace('.', ',')} KB`;
  return `${(bytes / 1024 / 1024).toFixed(1).replace('.', ',')} MB`;
}

/** OCI uses a fixed /v2/ endpoint on the public host, independently of the HTTP index. */
export function helmOCICommands(repoUrl: string, chart?: HelmChart) {
  const quote = (value: string) => "'" + value.replaceAll("'", "'\"'\"'") + "'";
  const host = new URL(repoUrl.replace(/^oci:/, "https:")).host;
  const pushUrl = chart?.ociRepository ? `oci://${host}/${chart.ociRepository.split('/').slice(0, -1).join('/')}` : repoUrl;
  const chartUrl = chart?.ociRepository ? `oci://${host}/${chart.ociRepository}` : `${repoUrl}/${chart?.sourceName}`;
  const version = chart?.versions.find((item) => item.oci)?.version;
  return {
    login: `helm registry login ${quote(host)} --username '<benutzername>'`,
    push: `helm push '<chart>-<version>.tgz' ${quote(pushUrl)}`,
    pull: chart && version ? `helm pull ${quote(chartUrl)} --version ${quote(version)}` : null,
  };
}

export interface RegistryChartsState {
  charts: Array<Pick<HelmChart, 'id' | 'sourceName' | 'ociRepository' | 'registrySpaceId' | 'registryPublic'>>;
  pushUrl: string;
  registryHost: string;
}
