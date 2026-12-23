import { useState } from 'react'
import { setTheme, theme, type Theme } from '../lib/theme'
import { Tabs } from '.'

export function ThemePicker() {
  const [now, setNow] = useState<Theme>(theme())
  return (
    <Tabs
      label="Theme"
      className="segments"
      value={now}
      options={[['system', 'System'], ['light', 'Light'], ['dark', 'Dark']]}
      onChange={(t) => {
        setTheme(t)
        setNow(t)
      }}
    />
  )
}
