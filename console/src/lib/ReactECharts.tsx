import EChartsReactCore from 'echarts-for-react/esm/core'
import type { EChartsReactProps } from 'echarts-for-react/esm/types'
import { echarts } from './echarts'

/** `echarts-for-react` bound to the console's ECharts, which registers only the parts it draws. */
export default function ReactECharts(props: EChartsReactProps) {
  return <EChartsReactCore echarts={echarts} {...props} />
}
