// types.ts exposes shared Ops chart display state for view components.

// ChartState selects a loading placeholder, empty message, or populated chart.
export type ChartState = 'loading' | 'empty' | 'ready'
