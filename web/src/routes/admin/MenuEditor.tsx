import { useEffect, useState } from 'react'

import { fetchMenu, saveMenu, type MenuItem, type MenuSection } from '../../lib/console'
import { useFollowMove } from '../../lib/focus'
import { useAsync } from '../../lib/useAsync'
import { ErrorNote, Loading } from '../../components/Layout'
import { DIETS } from '../../components/Diet'
import { useConsole } from './Console'
import {
  Aside,
  Button,
  Card,
  ConfirmButton,
  Empty,
  Field,
  Input,
  MoneyInput,
  SaveOutcome,
  Screen,
  Textarea,
  useSaving,
} from './ui'

/**
 * The menu editor (decision #12).
 *
 * Structured rather than a slab of text, because the same rows render the
 * restaurant page and the JSON-LD `Menu` that puts the inn in a search result —
 * and a price the machine can read has to be a number, not a line of prose.
 *
 * The whole menu saves as one document. That is how a menu is edited: courses
 * reordered, dishes moved between them, a whole section repriced in one sitting.
 * Reconciling that as a stream of per-row edits would be a diff algorithm here
 * whose failure mode is a half-applied menu on the public site; this way the
 * failure mode is the previous menu, unchanged.
 */
export function MenuEditor() {
  const { refresh } = useConsole()
  const loaded = useAsync(fetchMenu, [])
  const saving = useSaving(refresh)

  const [sections, setSections] = useState<MenuSection[] | null>(null)
  const { root, moved } = useFollowMove()

  // The loader owns the first value and the editor owns every value after it.
  // Without this the draft is thrown away each time the async hook settles.
  useEffect(() => {
    if (loaded.data) setSections(loaded.data)
  }, [loaded.data])

  function update(next: MenuSection[]) {
    setSections(next)
    saving.clear()
  }

  return (
    <Screen title="Menu" subtitle="What the kitchen is serving.">
      {loaded.loading && !loaded.data && <Loading what="the menu" />}
      {loaded.error && <ErrorNote error={loaded.error} />}

      <Aside>
        Turning a dish <em>off</em> keeps its description and its place for tomorrow; guests simply
        do not see it tonight. Leave a price empty for anything at market price or included in a
        set menu.
      </Aside>

      {sections?.length === 0 && (
        <Empty>Nothing on the menu yet. Add a course to start.</Empty>
      )}

      {/* contents, so the courses are still laid out by the screen itself;
          the box is only there to find their buttons in. */}
      <div ref={root} className="contents">
        {sections?.map((section, si) => (
          <Section
            key={si}
            section={section}
            onChange={(next) => update(sections.map((s, i) => (i === si ? next : s)))}
            onRemove={() => update(sections.filter((_, i) => i !== si))}
            onMove={(by) => {
              const next = [...sections]
              const target = si + by
              if (target < 0 || target >= next.length) return
              ;[next[si], next[target]] = [next[target], next[si]]
              moved(by < 0 ? courseUp : courseDown, target)
              update(next)
            }}
          />
        ))}
      </div>

      {sections && (
        <div className="flex flex-wrap gap-2">
          <Button
            onClick={() => update([...sections, { name: '', description: '', items: [] }])}
          >
            Add a course
          </Button>
          <Button
            kind="primary"
            onClick={() => saving.run(() => saveMenu(sections))}
            disabled={saving.working}
          >
            {saving.working ? 'Saving…' : 'Publish the menu'}
          </Button>
        </div>
      )}

      {/* Under the button that was pressed, not above a menu several
          screens long. */}
      <SaveOutcome saving={saving} saved="Saved. The restaurant page shows it now." />
    </Screen>
  )
}

const courseUp = 'Move this course up'
const courseDown = 'Move this course down'

function Section({
  section,
  onChange,
  onRemove,
  onMove,
}: {
  section: MenuSection
  onChange: (section: MenuSection) => void
  onRemove: () => void
  onMove: (by: number) => void
}) {
  function setItem(index: number, item: MenuItem) {
    onChange({ ...section, items: section.items.map((it, i) => (i === index ? item : it)) })
  }

  return (
    <Card>
      <Field label="Course">
        <Input
          value={section.name}
          placeholder="Starters"
          onChange={(e) => onChange({ ...section, name: e.target.value })}
        />
      </Field>
      <Field label="A line under it" hint="Optional. “Served until 3pm”, and so on.">
        <Input
          value={section.description}
          onChange={(e) => onChange({ ...section, description: e.target.value })}
        />
      </Field>

      {section.items.map((item, i) => (
        <div key={i} className="flex flex-col gap-2 rounded-lg border border-neutral-200 p-3">
          <Field label="Dish">
            <Input
              value={item.name}
              onChange={(e) => setItem(i, { ...item, name: e.target.value })}
            />
          </Field>
          <Field label="What is in it">
            <Textarea
              rows={2}
              value={item.description}
              onChange={(e) => setItem(i, { ...item, description: e.target.value })}
            />
          </Field>
          <div className="flex flex-wrap items-end gap-3">
            <Field label="Price">
              <MoneyInput
                cents={item.priceCents}
                placeholder="-"
                onCents={(priceCents) => setItem(i, { ...item, priceCents })}
                className="w-32"
              />
            </Field>
            <label className="flex items-center gap-2 py-3 text-sm">
              <input
                type="checkbox"
                checked={item.available}
                onChange={(e) => setItem(i, { ...item, available: e.target.checked })}
              />
              On tonight
            </label>
            <Button
              onClick={() =>
                onChange({ ...section, items: section.items.filter((_, j) => j !== i) })
              }
            >
              Remove the dish
            </Button>
          </div>

          {/*
            Buttons rather than checkboxes, and they show the same badge the
            guest sees so there is no guessing which letter the menu will print.
            Off is "not marked", not "contains it" — the hint below says so,
            because an owner reading these as a negative would tick them all.
          */}
          <div className="flex flex-wrap items-center gap-2">
            {DIETS.map((d) => {
              const on = item[d.key]
              return (
                <button
                  key={d.key}
                  type="button"
                  aria-pressed={on}
                  onClick={() => setItem(i, { ...item, [d.key]: !on })}
                  className={`flex items-center gap-2 rounded-lg border px-3 py-1.5 text-sm ${
                    // Ticked reads as selected, not as a black primary button:
                    // the same look as the console's other choices.
                    on
                      ? 'border-neutral-900 bg-neutral-900/5 font-medium text-neutral-900'
                      : 'border-neutral-300 text-neutral-600'
                  }`}
                >
                  <span
                    className={`inline-flex h-5 min-w-5 items-center justify-center rounded px-1 text-[10px] font-semibold ring-1 ring-inset ${d.className}`}
                  >
                    {d.abbr}
                  </span>
                  {d.label}
                </button>
              )
            })}
          </div>
        </div>
      ))}

      <p className="text-xs text-neutral-500">
        Leaving one of the three unticked means the dish has not been assessed for it; the menu
        prints no mark and makes no claim. Only tick what the kitchen can stand behind.
      </p>

      <div className="flex flex-wrap gap-2">
        <Button
          onClick={() =>
            onChange({
              ...section,
              items: [
                ...section.items,
                {
                  name: '',
                  description: '',
                  priceCents: 0,
                  available: true,
                  // Nothing claimed until somebody ticks it.
                  glutenFree: false,
                  vegan: false,
                  vegetarian: false,
                },
              ],
            })
          }
        >
          Add a dish
        </Button>
        <Button label={courseUp} onClick={() => onMove(-1)}>
          ↑
        </Button>
        <Button label={courseDown} onClick={() => onMove(1)}>
          ↓
        </Button>
      </div>
      <ConfirmButton
        confirm={`Yes, remove ${section.name || 'the course'}`}
        consequence="Every dish in it goes too, once you publish the menu."
        onConfirm={onRemove}
      >
        Remove the course
      </ConfirmButton>
    </Card>
  )
}
