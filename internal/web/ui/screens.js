import { createSettingsCodec } from './settings_codec.js';
import { createStatsCharts } from './stats_charts.js';

// Development keeps the templates and their code inline. Production loads
// each factory with its template before the router opens the screen.
export let settingsCodecFactory = typeof KONTORA_LAZY_SCREENS === 'undefined' ? createSettingsCodec : null;
export let statsChartsFactory = typeof KONTORA_LAZY_SCREENS === 'undefined' ? createStatsCharts : null;

const screens = new Map();
const retries = new Map();
let yaml;

export function loadSettingsYAML() {
  if (!yaml) {
    yaml = import('/vendor/yaml@2.9.1/yaml.mjs');
    void yaml.catch(() => { yaml = null; });
  }
  return yaml;
}

// Keep the template itself in the page so Alpine owns its lifetime and refs.
// A development page already contains all four screens.
export function loadScreen(view) {
  if (!['settings', 'stats', 'automations', 'bots'].includes(view)) return;
  if (view === 'settings') void loadSettingsYAML();
  const template = globalThis.document?.querySelector?.(`template[data-screen="${view}"]`);
  if (!template?.dataset?.module) return;
  const path = template.dataset.module;
  const match = /^\/bundle\/(settings|stats|automations|bots)-[0-9a-f]{16}\.js$/.exec(path);
  if (match?.[1] !== view) return Promise.reject(new Error('Invalid screen URL'));
  if (!screens.has(view)) {
    const retry = retries.get(view) || 0;
    const url = retry ? path + '?v=' + retry : path;
    screens.set(view, import(url).then(module => {
      if (view === 'settings') {
        if (typeof module.createSettingsCodec !== 'function') throw new Error('Missing Settings codec');
        settingsCodecFactory = module.createSettingsCodec;
      } else if (view === 'stats') {
        if (typeof module.createStatsCharts !== 'function') throw new Error('Missing Stats charts');
        statsChartsFactory = module.createStatsCharts;
      }
      template.innerHTML = module.default;
      delete template.dataset.module;
    }).catch(error => {
      screens.delete(view);
      retries.set(view, retry + 1);
      throw error;
    }));
  }
  return screens.get(view);
}
