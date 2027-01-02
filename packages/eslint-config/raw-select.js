export const noRawSelect = {
  meta: {
    schema: [{ type: "integer", minimum: 0 }],
    messages: { useShared: "Use the shared Select from @multica/ui/components/ui/select." },
  },
  create(context) {
    const allowance = context.options[0] ?? 0;
    let count = 0;
    return {
      "JSXOpeningElement[name.type='JSXIdentifier'][name.name='select']"(node) {
        count += 1;
        if (count > allowance) context.report({ node, messageId: "useShared" });
      },
    };
  },
};
