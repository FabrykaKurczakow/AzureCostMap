/**
 * A tab's empty state before the first cost sync, when every money route answers the
 * no-billing-currency 404 (`isNoCostData`). Text only: the caller supplies the element.
 */
export function NoCostData(): React.JSX.Element {
  return (
    <>
      No cost data synced yet — run <code>azurecostmap sync --month YYYY-MM</code>
    </>
  );
}
