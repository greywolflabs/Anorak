import {defineComponent, h, type PropType, type VNode} from 'vue';

// list renders as a list in lang, each item in the arg's tag and class, the words between as plain text
export type FmtArg = {text: string; tag?: 'b' | 'a' | 'span'; cls?: string; href?: string; list?: string[]; lang?: string};

// FleetFmt fills a translation's %s with its args as text nodes, so names and labels from the server never become HTML
export default defineComponent({
  props: {
    text: {type: String, required: true},
    args: {type: Array as PropType<FmtArg[]>, default: () => []},
  },
  setup: (props) => () => {
    const parts = props.text.split('%s');
    const out: (VNode | string)[] = [];
    for (const [i, p] of parts.entries()) {
      if (p) out.push(p);
      const a = props.args[i];
      if (i >= parts.length - 1 || !a) continue;
      if (!a.list) {
        out.push(h(a.tag ?? 'span', {class: a.cls, href: a.href}, a.text));
        continue;
      }
      for (const part of new Intl.ListFormat(a.lang || 'en', {type: 'conjunction'}).formatToParts(a.list)) {
        out.push(part.type === 'element' ? h(a.tag ?? 'span', {class: a.cls}, part.value) : part.value);
      }
    }
    return h('span', out);
  },
});
