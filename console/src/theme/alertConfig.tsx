import type { AlertProps, ConfigProviderProps } from 'antd'
import { colors as c, radii, typography as t } from './tokens'

type NoteType = NonNullable<AlertProps['type']>

const notes: Record<NoteType, (typeof c.notes)[keyof typeof c.notes]> = {
  info: c.notes.info,
  success: c.notes.success,
  warning: c.notes.warning,
  error: c.notes.danger
}

/** A note's mark: a text glyph in the note's colour on an 18px tile. */
function noteMark(glyph: string, type: NoteType) {
  return (
    <span
      aria-hidden="true"
      style={{
        display: 'inline-flex',
        alignItems: 'center',
        justifyContent: 'center',
        width: 18,
        height: 18,
        borderRadius: radii.sm,
        backgroundColor: notes[type].mark,
        color: notes[type].fg,
        fontSize: t.size.xs,
        fontWeight: 600,
        lineHeight: 1
      }}
    >
      {glyph}
    </span>
  )
}

/**
 * Every Alert of the console drawn as a note, set once on the root ConfigProvider (App.tsx). The radius and
 * padding are the Alert's theme tokens (antdTheme.ts). The colours are set here, on the note's own elements:
 * as theme tokens they would be colorInfo, colorError and the rest, which antd writes as CSS variables on the
 * Alert, so a danger button or a tag inside the note would take them too.
 */
export const alertConfig: NonNullable<ConfigProviderProps['alert']> = {
  infoIcon: noteMark('i', 'info'),
  successIcon: noteMark('✓', 'success'),
  warningIcon: noteMark('!', 'warning'),
  errorIcon: noteMark('!', 'error'),
  styles: ({ props }) => ({
    // antd hands the type it settled on: the one given, else warning for a banner and info otherwise.
    root: { backgroundColor: notes[props.type ?? 'info'].bg, borderColor: 'transparent' },
    icon: {
      // 10px between the mark and the text. antd takes this gap from marginXS (marginSM with a description),
      // tokens that also space the close button and the action.
      marginInlineEnd: 10,
      // With a description antd aligns the mark to the top: 1px down centres the tile on the title's first line.
      // A note with only a description starts with smaller text, which the tile already sits on.
      marginTop: props.description && (props.title ?? props.message) ? 1 : undefined
    }
  })
}
