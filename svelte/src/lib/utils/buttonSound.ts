import type { SoundName } from 'button-sounds';

/** Optional tactile sounds for Svelte elements, powered by button-sounds. */
export interface ButtonSoundOptions {
	/** Explicitly opt in; defaults to false. */
	enabled?: boolean;
	/** A sound name from https://buttons.joshwcomeau.com/. */
	name?: SoundName;
	/** Playback volume from 0 to 1. */
	volume?: number;
}

/** Svelte action. Enable only after the user has opted in to sound. */
export function buttonSound(node: HTMLElement, initial: ButtonSoundOptions = {}) {
	let options = initial;
	let cleanup: (() => void) | undefined;
	let generation = 0;

	function configure() {
		const current = ++generation;
		cleanup?.();
		cleanup = undefined;
		if (!options.enabled || typeof window === 'undefined') return;
		const { name = 'hi75-soft', volume = 0.3 } = options;
		void import('button-sounds')
			.then(({ wireUp }) => {
				if (current !== generation) return;
				cleanup = wireUp(node, name, { volume: Math.max(0, Math.min(1, volume)) });
			})
			.catch(() => {
				// Audio is optional; an unavailable player must not break the control.
			});
	}
	configure();
	return {
		update(next: ButtonSoundOptions) {
			options = next;
			configure();
		},
		destroy() {
			generation++;
			cleanup?.();
		}
	};
}
