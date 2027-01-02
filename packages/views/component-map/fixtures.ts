// A sample map for tests. The project is made up.
export function storefrontMap(layout: "TB" | "LR" | "rows" = "rows", cartStatus = "open") {
  return `# Storefront

Map id: \`storefront/checkout\`

## Selling

| Id | Name | Problem | Status | Step | Links |
| --- | --- | --- | --- | --- | --- |
| \`storefront/catalog\` | Catalog | Photos load slowly on phones | partial | 1 | - |
| \`storefront/cart\` | Cart | Items vanish after sign-in | ${cartStatus} | 2 | [Demo](https://example.com/cart) |

## After the sale

| Id | Name | Problem | Status | Step | Links |
| --- | --- | --- | --- | --- | --- |
| \`storefront/orders\` | Orders | Cancelled orders stay open | done | - | - |

| From | To | Label | State |
| --- | --- | --- | --- |
| \`storefront/catalog\` | \`storefront/cart\` | product | works |
| \`storefront/cart\` | \`storefront/orders\` | basket | missing |
| \`storefront/orders\` | \`storefront/reports\` | totals | works |

\`\`\`mermaid
%% layout: ${layout}
graph TD
\`\`\`
`;
}
