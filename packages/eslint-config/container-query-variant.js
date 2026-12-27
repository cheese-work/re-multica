// Tailwind writes a max-width container query as `@max-2xl:`. The reversed
// `max-@2xl:` is not a class: it generates no CSS and fails silently, so the
// layout it was meant to change never does.

const WRONG = /(?<![\w-])max-@/;

export default {
  rules: {
    "container-query-variant": {
      meta: {
        type: "problem",
        messages: {
          wrongOrder: "`max-@…` is not a Tailwind variant and does nothing. Write `@max-…`, e.g. `@max-2xl:`.",
        },
      },
      create(context) {
        const check = (node, text) => {
          if (typeof text === "string" && WRONG.test(text)) context.report({ node, messageId: "wrongOrder" });
        };
        return {
          Literal: (node) => check(node, node.value),
          TemplateElement: (node) => check(node, node.value.raw),
        };
      },
    },
  },
};
