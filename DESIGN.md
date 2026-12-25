# Design

`PRODUCT.md` says what the product is and wins over this page.

- **Target:** `/22` in `tools/design-lab-2` (`src/designs/d22`), built as the Atlas theme.
- **Tokens:** `internal/themes/builtin/atlas/theme.toml`. Components use the token classes
  (`bg-surface`, `text-text-muted`, …), never raw colours.
- **Theme rules:** `docs/themes/authoring.md` and `docs/themes/catalog.md`.

## Type

Uppercase micro-labels are 11–11.5px. Body text and hints (empty states, notes under fields,
warnings, footers) are at least 12px, and hints are at least as strong as `text-text-muted`.
Numbers use `tabular-nums`. Fonts are bundled: the app never fetches one.

## Controls (`apps/ui/src/components/ds/`)

`ds/` is shadcn/ui (Radix primitives, copied into the repo) and the source of truth for controls.
Import from `@/components/ds/<name>`. Never use a native `<select>`, `<input type="number">` or
hand-made field and toggle classes. `ui.tsx` keeps thin adapters (`SegRow`, `TogglePill`,
`TierBadge`, `btnPrimary`, `btnNeutral`).

| Component | Variants and key props | Use when |
|---|---|---|
| `Button` | `variant`: primary, neutral, ghost, link, quiet, danger; `size`: sm, md, lg, icon, none; `asChild` | Any action. One primary per view region; icon-only buttons use `size="icon"` and a Tooltip. |
| `Input`, `Textarea` | shared `fieldClass` | Free text. `aria-invalid` shows an error ring. |
| `Select` | `value`, `onValueChange`; labelled groups | More than 4 options, or any dynamic list (runners, resolutions, sort). |
| `NumberField` | `value: number \| undefined`, `onChange`, `min`, `max`, `step`, `hideSteppers`; clamps on blur, empty = unset | Every numeric setting. |
| `Switch` | `checked`, `onCheckedChange` | A standalone boolean. `TogglePill` is the visual-only version inside clickable rows. |
| `ToggleGroup` | single or multiple | Backs `SegRow`; use `SegRow` for 2-5 fixed options. |
| `ScrollArea` | `orientation`: vertical, horizontal, both; `viewportClassName`, `viewportRef` | Any horizontal strip and any bounded scrolling region. |
| `Dialog` | `DialogContent label` | Modals, through `Modal` (`label`, `onClose`, `className`, `dismissable`). |
| `Badge` | `variant`: platinum, gold, silver, bronze, borked, neutral, accent, ok, info | Tier and store pills. `TierBadge` wraps it. |
| `Tooltip` | 300 ms delay | Icon-only buttons. The app has one `TooltipProvider`. |
| `Label`, `Separator` | | Field captions; dividers. |
