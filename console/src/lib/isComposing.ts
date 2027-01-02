import type { KeyboardEvent } from 'react'

/**
 * Whether a key goes to an input method (Japanese, Chinese), where Enter picks a suggestion. Safari ends the
 * composition before it sends that Enter, which then only shows as key code 229.
 */
export const isComposing = (event: KeyboardEvent) => event.nativeEvent.isComposing || event.keyCode === 229
