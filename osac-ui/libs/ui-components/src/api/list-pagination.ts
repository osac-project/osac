interface PaginatedListPage<Item> {
  items: Item[];
  size: number;
  total: number;
}

export const fetchAllListPages = async <Item, Page extends PaginatedListPage<Item>>(
  fetchPage: (offset: number) => Promise<Page>,
): Promise<Page> => {
  let page = await fetchPage(0);
  const items = [...page.items];
  if (items.length === 0 && page.total > 0) {
    throw new Error('The list ended before all results were loaded.');
  }

  while (items.length < page.total) {
    page = await fetchPage(items.length);
    if (page.items.length === 0 && items.length < page.total) {
      throw new Error('The list ended before all results were loaded.');
    }
    items.push(...page.items);
  }

  return { ...page, items, size: items.length };
};
