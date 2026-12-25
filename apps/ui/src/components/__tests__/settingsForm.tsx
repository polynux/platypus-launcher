import React from 'react';
import { GeneralSettings, useGameSettingsDraft } from '../SettingsModal';

/** The General settings form over a draft of its own, as the settings dialog mounts it. */
export function SettingsForm(p: Omit<React.ComponentProps<typeof GeneralSettings>, 'draftState'>) {
  return <GeneralSettings {...p} draftState={useGameSettingsDraft(p.game)} />;
}
