import { describe, expect, it } from 'vitest'
import { render, screen } from '@testing-library/react'

import FileContentView from '../FileContentView'

describe('FileContentView', () => {
  it('plain text stays raw', () => {
    render(<FileContentView path="outputs/n.narration.txt" content={'Watch the cursor.\nIt moves.'} />)
    expect(screen.getByTestId('file-raw')).toHaveTextContent('Watch the cursor.')
  })
  it('code files show their text in the code viewer (raw while it loads)', async () => {
    render(<FileContentView path="validate.py" content={'def main():\n    return 0\n'} />)
    expect(await screen.findByText(/def main/)).toBeInTheDocument()
  })
})
