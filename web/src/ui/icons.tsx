const PATHS = {
  home: 'M10 1 0 10h3v9h5v-6h4v6h5v-9h3z',
  search:
    'M8 1a7 7 0 1 0 4.200 12.600l5 5 1.400-1.400-5-5A7 7 0 0 0 8 1zm0 2a5 5 0 1 1 0 10A5 5 0 0 1 8 3z',
  trash: 'M7 1h6l1 2h4v2H2V3h4zM3.500 6.500h13L15.500 19h-11z',
  bell: 'M10 0a2 2 0 0 0-2 2v.6C5 3.500 3 6 3 9v5l-2 2v1h18v-1l-2-2V9c0-3-2-5.500-5-6.400V2a2 2 0 0 0-2-2zM8 18a2 2 0 0 0 4 0z',
  close:
    'M3.400 2 2 3.400 8.600 10 2 16.600 3.400 18 10 11.400 16.600 18 18 16.600 11.400 10 18 3.400 16.600 2 10 8.600z',
};

export const Icon = ({ name }: { name: keyof typeof PATHS }) => (
  <svg viewBox="0 0 20 20" aria-hidden="true" className="ico">
    <path d={PATHS[name]} />
  </svg>
);
