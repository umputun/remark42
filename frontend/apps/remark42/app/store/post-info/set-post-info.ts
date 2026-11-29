import type { PostInfo } from '../../common/types';

import type { POST_INFO_SET_ACTION } from './types.ts';
import { POST_INFO_SET } from './types.ts';

export function setPostInfo(info: PostInfo) {
  return {
    type: POST_INFO_SET,
    info,
  } as POST_INFO_SET_ACTION;
}
