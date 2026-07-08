/**
 * Vitest setup — extends `expect` with @testing-library/jest-dom's
 * DOM matchers (toBeInTheDocument, toHaveTextContent, etc.) and
 * silences React 18 StrictMode warnings that would otherwise spam
 * the test output.
 */
import '@testing-library/jest-dom/vitest';