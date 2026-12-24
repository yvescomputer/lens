import './charts.css'

interface Props {
  values: (number | null)[]
  /** Drawn as a dashed line, with the part of the curve beyond it in the alarm colour. */
  threshold?: { value: number; below: boolean }
  width?: number
  height?: number
}

/** A curve the size of a word. It repeats what the text beside it says, so it is hidden from screen readers. */
export function Mini({ values, threshold, width = 160, height = 34 }: Props) {
  const known = values.filter((v): v is number => v !== null)
  if (known.length < 2) return <svg className="mini" viewBox={`0 0 ${width} ${height}`} aria-hidden="true"><path className="mini-line" d={`M0 ${height - 1}H${width}`} opacity=".3" /></svg>
  const top = Math.max(...known, threshold?.value ?? 0) || 1
  const low = Math.min(...known, 0)
  const y = (v: number) => height - 1.5 - ((v - low) / (top - low)) * (height - 4)
  let d = ''
  let pen = 'M'
  values.forEach((v, i) => {
    if (v === null) return void (pen = 'M')
    d += `${pen}${((i / (values.length - 1)) * width).toFixed(1)} ${y(v).toFixed(1)}`
    pen = 'L'
  })
  const line = threshold && y(threshold.value)
  return (
    <svg className="mini" viewBox={`0 0 ${width} ${height}`} preserveAspectRatio="none" aria-hidden="true">
      {line !== undefined && <path className="mini-limit" d={`M0 ${line.toFixed(1)}H${width}`} />}
      <path className="mini-line" d={d} />
      {line !== undefined && <path className="mini-line hot" d={d} style={{ clipPath: threshold!.below ? `inset(${line}px 0 -4px 0)` : `inset(-4px 0 ${height - line}px 0)` }} />}
    </svg>
  )
}
