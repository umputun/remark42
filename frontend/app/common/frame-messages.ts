/**
 * The messages that name the widget's two frames, comments first and profile second. The embed script
 * has no catalogue to read them from, so `translation:generate` writes their translations into
 * frame-names.ts. Apart from the code that reads that file, which the generator must run without.
 */
export const frameMessages = [
  { id: 'user.comments', defaultMessage: 'Comments' },
  { id: 'profile.title', defaultMessage: 'Profile' },
];
