import {GetUserInfoResponse, Info, Version} from '../models';
import requests from './requests';

let info: Promise<Info>; // we cache this globally rather than in localStorage so it is requested once per page refresh
let version: Promise<Version>;
let userInfo: Promise<GetUserInfoResponse>;

export const InfoService = {
    getInfo() {
        if (info) {
            return info;
        }
        info = requests
            .get(`api/v1/info`)
            .then(res => res.body as Info)
            .catch(err => {
                info = undefined;
                throw err;
            });
        return info;
    },

    getVersion() {
        if (version) {
            return version;
        }
        version = requests
            .get(`api/v1/version`)
            .then(res => res.body as Version)
            .catch(err => {
                version = undefined;
                throw err;
            });
        return version;
    },

    getUserInfo() {
        if (userInfo) {
            return userInfo;
        }
        userInfo = requests
            .get(`api/v1/userinfo`)
            .then(res => res.body as GetUserInfoResponse)
            .catch(err => {
                userInfo = undefined;
                throw err;
            });
        return userInfo;
    },

    collectEvent(name: string) {
        return requests.post(`api/v1/tracking/event`).send({name});
    }
};
