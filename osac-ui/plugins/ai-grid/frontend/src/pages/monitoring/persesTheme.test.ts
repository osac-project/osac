// @vitest-environment jsdom
// jsdom: @perses-dev/components requires its font CSS, which Node cannot load.
import { describe, expect, it } from 'vitest';
import { patternFlyTheme, patternflyChartsMultiUnorderedPalette } from './persesTheme';

describe('patternFlyTheme', () => {
  it("uses PatternFly's 35-color unordered chart palette, as hex for ECharts' canvas", () => {
    expect(patternflyChartsMultiUnorderedPalette).toHaveLength(35);
    expect(patternflyChartsMultiUnorderedPalette[0]).toBe('#0066cc');
    expect(patternflyChartsMultiUnorderedPalette.every((c) => /^#[0-9a-f]{6}$/i.test(c))).toBe(true);
  });

  it('styles Perses with PatternFly fonts and the palette', () => {
    const { muiTheme, chartsTheme } = patternFlyTheme('light', 2026);
    expect(muiTheme.palette.mode).toBe('light');
    expect(muiTheme.typography.fontFamily).toBe('var(--pf-t--global--font--family--body)');
    expect(chartsTheme.echartsTheme.color).toEqual(patternflyChartsMultiUnorderedPalette);
  });

  it('gives ECharts a literal font stack, since a <canvas> ignores CSS variables', () => {
    const { chartsTheme } = patternFlyTheme('light', 2026);
    const textStyle = chartsTheme.echartsTheme.textStyle as { fontFamily: string; fontSize: number };
    expect(textStyle.fontFamily).toMatch(/^"Red Hat Text"/);
    expect(textStyle.fontFamily).not.toContain('var(');
    expect(textStyle.fontSize).toBe(12);
  });

  it("leaves room above the plot for the y axis's top label, keeping Perses's other grid values", () => {
    const { chartsTheme } = patternFlyTheme('light', 2026);
    expect(chartsTheme.echartsTheme.grid).toMatchObject({ top: 10, right: 20, left: 20, containLabel: true });
  });

  it.each(['light', 'dark'] as const)("gives ECharts' HTML tooltip PatternFly's inverse colors (%s)", (mode) => {
    const { chartsTheme } = patternFlyTheme(mode, 2026);
    expect(chartsTheme.echartsTheme.tooltip).toMatchObject({
      backgroundColor: 'var(--pf-t--global--background--color--inverse--default)',
      borderColor: 'var(--pf-t--global--background--color--inverse--default)',
      textStyle: { color: 'var(--pf-t--global--text--color--inverse)' },
    });
  });

  it.each(['light', 'dark'] as const)(
    "gives Perses's info and description tooltips the theme's floating surface under its text (%s)",
    (mode) => {
      const { muiTheme } = patternFlyTheme(mode, 2026);
      // InfoTooltip and PanelDescriptionTooltip: background.tooltip behind text.primary.
      expect(muiTheme.palette.background.tooltip).toBe('var(--pf-t--global--background--color--floating--default)');
      expect(muiTheme.palette.text.primary).toBe(mode === 'dark' ? '#ffffff' : '#151515');
      // Any other MUI tooltip on the page looks the same.
      expect(muiTheme.components?.MuiTooltip?.styleOverrides?.tooltip).toMatchObject({
        backgroundColor: 'var(--pf-t--global--background--color--floating--default)',
        color: 'var(--pf-t--global--text--color--regular)',
      });
    },
  );

  it.each(['light', 'dark'] as const)('uses the floating surface for Monitoring autocomplete menus (%s)', (mode) => {
    const { muiTheme } = patternFlyTheme(mode, 2026);
    expect(muiTheme.components?.MuiAutocomplete?.styleOverrides?.paper).toMatchObject({
      backgroundColor: 'var(--pf-t--global--background--color--floating--default)',
    });
  });

  it("has a dark variant for PatternFly's dark theme, with light text on the canvas", () => {
    const { muiTheme, chartsTheme } = patternFlyTheme('dark', 2026);
    expect(muiTheme.palette.mode).toBe('dark');
    expect(muiTheme.palette.text.primary).toBe('#ffffff');
    expect(chartsTheme.thresholds.defaultColor).toBe('#ffffff');
    // Links and selected items: PatternFly's dark brand blue, not the light one (#004d99).
    expect(muiTheme.palette.primary.main).toBe('#92c5f9');
  });

  it('fits two legend rows in the 40px legend box', () => {
    const { muiTheme } = patternFlyTheme('light', 2026);
    expect(muiTheme.components?.MuiListItemText?.styleOverrides?.dense).toEqual({ marginTop: 1, marginBottom: 1 });
  });
});
