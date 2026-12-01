import { classes, element, setAttributes, type AttributeValue } from '../../common/dom.ts';
import { arrowIcon } from '../icons.ts';
import styles from './select.module.css';

interface SelectItem {
  label: string | number;
  value: string | number | undefined;
}

interface SelectProps {
  /** fixed for the life of the select */
  items: SelectItem[];
  /** fixed */
  size?: 'sm' | 'md';
  /** the item shown and selected; the first one when not given */
  selected?: SelectItem;
  /** fixed */
  title?: string;
  /**
   * set on
   *   the native select; fixed
   */
  attributes?: Record<string, AttributeValue>;
  /** called with the value of the option picked */
  onChange?: (value: string) => void;
}

const ICON_SIZE = { sm: 10, md: 12 };

/**
 * A select drawn as the preact Select draws it: the selected item's label over a native select
 * that holds every item. A pick the reader makes stays until the selected item passed changes, as
 * with the preact one, so with none passed the label stays the first item's after a change.
 */
export function selectElement(initial: SelectProps) {
  let props = initial;
  let focused = false;
  const { items } = initial;
  let drawnSelected: string | number | undefined = (initial.selected ?? items[0]).value;

  const root = element('span', { 'data-testid': 'select-root' });
  const label = document.createTextNode('');
  const size = props.size ?? 'md';
  const arrow = arrowIcon(ICON_SIZE[size], {
    'data-testid': 'select-arrow',
    class: classes('select-arrow', styles.arrow),
  });
  const select = element('select', { class: classes('select-element', styles.select) });
  if (initial.attributes) {
    setAttributes(select, initial.attributes);
  }
  if (initial.title !== undefined) {
    select.title = initial.title;
  }
  select.append(
    ...items.map((item) => {
      // an item with no value takes its label as the value, as an option with no value attribute does
      const option = element('option', item.value === undefined ? {} : { value: String(item.value) }, [
        String(item.label),
      ]);
      option.selected = item.value === drawnSelected;
      return option;
    })
  );
  select.addEventListener('focus', () => {
    focused = true;
    render();
  });
  select.addEventListener('blur', () => {
    focused = false;
    render();
  });
  select.addEventListener('change', () => props.onChange?.(select.value));
  root.append(label, arrow, select);
  render();

  function render() {
    const selected = props.selected ?? items[0];

    root.className = classes(
      'select',
      styles.root,
      styles[size],
      focused && styles.rootFocused,
      focused && 'select_focused',
      size === 'sm' && 'select_sm'
    );
    label.data = String(selected.label);

    // the selection moves only when the selected item passed changes, so a pick the reader made stays
    if (selected.value !== drawnSelected) {
      drawnSelected = selected.value;
      items.forEach((item, i) => {
        select.options[i].selected = item.value === selected.value;
      });
    }
  }

  return {
    root,
    update(next: SelectProps) {
      props = next;
      render();
    },
  };
}
