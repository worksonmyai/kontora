// Bundle entry. esbuild compiles this and everything it imports into one IIFE
// served as /app.js.
//
// Each import below is a mixin factory returning part of one flat Alpine
// component, the shape settings.js and stats.js already had. They are merged
// into one object, so `this` inside any of them is the whole component and a
// method may call across module lines freely. No two mixins may define the
// same key; merge() throws if they do.
import { kontoraActivity } from './activity.js';
import { kontoraActivityMarkup } from './activity_markup.js';
import { kontoraAgentPicker } from './agent_picker.js';
import { kontoraApp } from './app.js';
import { kontoraAutomations } from './automations.js';
import { kontoraArchive, archiveDerive } from './archive.js';
import { kontoraAssistant, assistantStream } from './assistant.js';
import { kontoraAssistantFloating } from './assistant_floating.js';
import { kontoraAssistantMarkup } from './assistant_markup.js';
import { kontoraBoard } from './board.js';
import { kontoraBots } from './bots.js';
import { kontoraBoardFilters } from './board_filters.js';
import { kontoraBoardQuery } from './board_query.js';
import { kontoraTicketFields } from './ticket_fields.js';
import { kontoraCreate } from './create.js';
import { kontoraCreateComposer } from './create_composer.js';
import { kontoraCompanion } from './companion.js';
import { kontoraArtifacts } from './artifacts.js';
import { kontoraDetail } from './detail.js';
import { kontoraDetailView } from './detail_view.js';
import { kontoraDialogs } from './dialogs.js';
import { kontoraDetailMarkup } from './detail_markup.js';
import { kontoraLifecycle } from './lifecycle.js';
import { kontoraEpics } from './epics.js';
import { kontoraFilter } from './filter.js';
import { kontoraFollowUp } from './follow_up.js';
import { kontoraMarkdown } from './markdown.js';
import { kontoraMobile } from './mobile.js';
import { kontoraNotes } from './notes.js';
import { kontoraNotify } from './notify.js';
import { kontoraPalette } from './palette.js';
import { kontoraPaletteFilters } from './palette_filters.js';
import { kontoraPluginCommands } from './plugin_commands.js';
import { pluginForms } from './plugin_forms.js';
import { kontoraPlugins } from './plugins.js';
import { kontoraRelations } from './relations.js';
import { kontoraReviewQueue } from './review_queue.js';
import { kontoraRunConfirm } from './run_confirm.js';
import { kontoraSettings } from './settings.js';
import { kontoraSupervisor } from './supervisor.js';
import { statsDerive, kontoraStats } from './stats.js';
import { kontoraTerminal, termState } from './terminal.js';
import { kontoraTickets } from './tickets.js';
import { kontoraTicketInputs } from './ticket_inputs.js';
import { kontoraTransfers } from './transfers.js';
import { kontoraToday } from './today.js';
import { kontoraTicketLookup } from './ticket_lookup.js';
import { kontoraSources } from './sources.js';
import { kontoraWhatsNew } from './whats_new.js';

// Object.assign would read each source's getters as it copied them, and
// `columns` and `createPreviewYaml` would then run against a half-built
// component. Copying descriptors keeps a getter a getter, so it evaluates on
// the merged object the way it did when all of this was one literal.
//
// Throwing on a repeated key is the point of doing this by hand: a silent
// overwrite loses whichever method was defined first, and the symptom is a
// dead button rather than an error. Failing here fails wherever the bundle
// runs, browser included, not only under the node test.
function merge(...mixins) {
  const component = {};
  for (const mixin of mixins) {
    for (const key of Reflect.ownKeys(mixin)) {
      if (Object.hasOwn(component, key)) throw new Error(`kontora(): two mixins define ${String(key)}`);
    }
    Object.defineProperties(component, Object.getOwnPropertyDescriptors(mixin));
  }
  return component;
}

function kontora() {
  return merge(
    kontoraApp(),
    kontoraAutomations(),
    kontoraBots(),
    kontoraTickets(),
    kontoraTicketLookup(),
    kontoraSources(),
    kontoraTransfers(),
    kontoraTicketFields(),
    kontoraCreate(),
    kontoraCreateComposer(),
    kontoraAgentPicker(),
    kontoraArtifacts(),
    kontoraDetail(),
    kontoraDetailView(),
    kontoraDialogs(),
    kontoraDetailMarkup(),
    kontoraTicketInputs(),
    kontoraLifecycle(),
    kontoraBoard(),
    kontoraBoardFilters(),
    kontoraBoardQuery(),
    kontoraReviewQueue(),
    kontoraFilter(),
    kontoraFollowUp(),
    kontoraTerminal(),
    kontoraPalette(),
    kontoraPaletteFilters(),
    kontoraPluginCommands(),
    pluginForms(),
    kontoraPlugins(),
    kontoraMarkdown(),
    kontoraNotes(),
    kontoraNotify(),
    kontoraRelations(),
    kontoraRunConfirm(),
    kontoraActivity(),
    kontoraActivityMarkup(),
    kontoraMobile(),
    kontoraSettings(),
    kontoraStats(),
    kontoraToday(),
    kontoraArchive(),
    kontoraEpics(),
    kontoraSupervisor(),
    kontoraAssistant(),
    kontoraAssistantFloating(),
    kontoraAssistantMarkup(),
    kontoraCompanion(),
    kontoraWhatsNew(),
  );
}

// An IIFE encapsulates everything, so the values reached from outside it have
// to be assigned explicitly:
//
//   kontora         index.html's x-data="kontora()"
//   termState       the xterm handles, which the node suite drives directly
//   assistantStream the assistant's EventSource handle, driven the same way
//   statsDerive     the stats bucketing, which the node suite drives directly
//   archiveDerive   the archive's filter and sort, driven the same way
//
// theme.js stays separate so it can run before first paint. The bundle calls
// its shared theme helpers as globals.
globalThis.kontora = kontora;
globalThis.termState = termState;
globalThis.assistantStream = assistantStream;
globalThis.statsDerive = statsDerive;
globalThis.archiveDerive = archiveDerive;
