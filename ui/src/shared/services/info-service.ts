import {GetUserInfoResponse, Info, Version} from '../models';
import requests from './requests';

let info: Promise<Info>; // we cache this globally rather than in localStorage so it is requested once per page refresh
let version: Promise<Version>;
let userInfo: Promise<GetUserInfoResponse>;

function cache<T>(current: () => Promise<T> | undefined, set: (promise: Promise<T> | undefined) => void, request: () => Promise<T>): Promise<T> {
    const existing = current();
    if (existing) {
        return existing;
    }
    const promise = request();
    set(promise);
    void promise.catch(() => {
        // A rejected request must not stay cached forever; only clear the entry
        // if a newer caller has not already replaced it.
        if (current() === promise) {
            set(undefined);
        }
    });
    return promise;
}

export const InfoService = {
    getInfo() {
        return cache(
            () => info,
            promise => (info = promise),
            () => requests.get(`api/v1/info`).then(res => res.body as Info)
        );
    },

    getVersion() {
        return cache(
            () => version,
            promise => (version = promise),
            () => requests.get(`api/v1/version`).then(res => res.body as Version)
        );
    },

    getUserInfo() {
        return cache(
            () => userInfo,
            promise => (userInfo = promise),
            () => requests.get(`api/v1/userinfo`).then(res => res.body as GetUserInfoResponse)
        );
    },

    clearCache() {
        info = undefined;
        version = undefined;
        userInfo = undefined;
    },

    invalidate() {
        InfoService.clearCache();
    },

    collectEvent(name: string) {
        return requests.post(`api/v1/tracking/event`).send({name});
    }
};
